"""Plume Voice 开源参考流式 TTS 服务端（基于 VoxCPM2，兼容 OpenAI `/v1/audio/speech`）。

特性：
- 低延迟流式输出（同时支持 `pcm` 原始 PCM16LE 流与 `wav` 流），自动携带 `X-Audio-Sample-Rate` 响应头；
- 零参考音频也可直接 zero-shot 开箱发声；支持通过 `TTS_REF_WAV` / `TTS_REF_TEXT` 克隆自定义中英主音色，以及通过 `TTS_EN_REF_WAV` / `TTS_EN_REF_TEXT` 配置纯英文单词与例句专属参考音色；
- 纯英文单词与例句专项优化：孤立英文单词句首规范化与句末锚点、自动提升采样步数与引导系数、流式裁剪前导冗余空白并严格保留首尾 40ms 辅音保护缓冲，杜绝吞首尾音与中式串腔。
"""

from __future__ import annotations

import torch

if not hasattr(torch.jit, "script"):
    torch.jit.script = lambda f=None, *a, **k: f  # type: ignore[assignment]

import asyncio
import os
import re
import struct
import threading
import time
from typing import Dict, Iterator, List, Optional

import numpy as np
from fastapi import FastAPI, HTTPException
from fastapi.middleware.cors import CORSMiddleware
from fastapi.responses import StreamingResponse
from pydantic import BaseModel, Field
from voxcpm import VoxCPM

MODEL_ID = os.environ.get("TTS_MODEL", os.environ.get("VOXCPM_MODEL_DIR", "openbmb/VoxCPM2")).strip()
HOST = os.environ.get("TTS_HOST", "0.0.0.0").strip()
PORT = int(os.environ.get("TTS_PORT", "8091"))

# 可选自定义音色参考音频（留空则使用模型内置 zero-shot 音色，零额外素材即可开箱发声）
TTS_REF_WAV = os.environ.get("TTS_REF_WAV", "").strip()
TTS_REF_TEXT = os.environ.get("TTS_REF_TEXT", "").strip()
TTS_EN_REF_WAV = os.environ.get("TTS_EN_REF_WAV", "").strip()
TTS_EN_REF_TEXT = os.environ.get("TTS_EN_REF_TEXT", "").strip()

WORD_NORM_RULES = [
    (re.compile(r"\bPRO\b"), "Pro"),
    (re.compile(r"\bMAX\b"), "Max"),
    (re.compile(r"\bULTRA\b"), "Ultra"),
    (re.compile(r"\bMINI\b"), "Mini"),
    (re.compile(r"\bREADME\b"), "Read Me"),
    (re.compile(r"\bMACOS\b"), "macOS"),
    (re.compile(r"\bLINUX\b"), "Linux"),
    (re.compile(r"\bWINDOWS\b"), "Windows"),
]

_CJK_RE = re.compile(r"[\u3400-\u4dbf\u4e00-\u9fff\uf900-\ufaff]")
_ASCII_LETTER_RE = re.compile(r"[A-Za-z]")
_EN_WORD_TOKEN_RE = re.compile(r"[A-Za-z]+(?:['’-][A-Za-z]+)*")


def is_pure_english(text: str) -> bool:
    s = (text or "").strip()
    if not s:
        return False
    return bool(_ASCII_LETTER_RE.search(s)) and not bool(_CJK_RE.search(s))


def is_short_english_phrase(text: str) -> bool:
    if not is_pure_english(text):
        return False
    s = text.strip()
    if len(s) > 42:
        return False
    words = _EN_WORD_TOKEN_RE.findall(s)
    return 1 <= len(words) <= 4


def normalize_for_speech(text: str) -> str:
    s = text.strip()
    for pat, repl in WORD_NORM_RULES:
        s = pat.sub(repl, s)
    return re.sub(r"\s+", " ", s)


def prepare_segment_for_english(seg: str, short_en: bool) -> str:
    s = seg.strip()
    if not s:
        return s
    if short_en:
        if s[0].islower() and s[1:].islower():
            s = s[0].upper() + s[1:]
        if s[-1] not in ".!?。！？":
            s = s + "."
    return s


def split_chunks(text: str, max_chars: int = 180) -> List[str]:
    text = normalize_for_speech(text)
    if len(text) <= max_chars:
        return [text] if text else []
    parts = re.split(r"(?<=[。！？!?；;\n])", text)
    chunks: List[str] = []
    buf = ""
    for p in parts:
        p = p.strip()
        if not p:
            continue
        if len(buf) + len(p) <= max_chars:
            buf = (buf + " " + p).strip() if buf and p[0].isascii() and buf[-1].isascii() else buf + p
        else:
            if buf:
                chunks.append(buf)
            if len(p) <= max_chars:
                buf = p
            else:
                sub = re.split(r"(?<=[，,])", p)
                cur = ""
                for sp in sub:
                    if len(cur) + len(sp) <= max_chars:
                        cur += sp
                    else:
                        if cur:
                            chunks.append(cur)
                        cur = sp
                buf = cur
    if buf:
        chunks.append(buf)
    return chunks


def make_wav_header(sample_rate: int, channels: int = 1, bits_per_sample: int = 16, data_size: int = 0xFFFFFFFF) -> bytes:
    byte_rate = sample_rate * channels * (bits_per_sample // 8)
    block_align = channels * (bits_per_sample // 8)
    riff_size = 0xFFFFFFFF if data_size == 0xFFFFFFFF else (36 + data_size)
    return struct.pack(
        "<4sI4s4sIHHIIHH4sI",
        b"RIFF", riff_size, b"WAVE",
        b"fmt ", 16, 1, channels, sample_rate, byte_rate, block_align, bits_per_sample,
        b"data", data_size,
    )


def float_to_pcm16(chunk: np.ndarray) -> bytes:
    arr = np.asarray(chunk, dtype=np.float32).reshape(-1)
    if arr.size == 0:
        return b""
    np.clip(arr, -1.0, 1.0, out=arr)
    return (arr * 32767.0).astype("<i2").tobytes()


app = FastAPI(title="Plume Voice Streaming TTS (Open Reference Server)", version="1.0.0")
app.add_middleware(
    CORSMiddleware,
    allow_origins=["*"],
    allow_methods=["*"],
    allow_headers=["*"],
)

_model: Optional[VoxCPM] = None
_sample_rate: int = 48000
_prompt_caches: Dict[str, Optional[dict]] = {}
_gpu_lock = threading.Lock()
_loaded_at: float = 0.0


def _ensure_trailing_space(prompt_text: str) -> str:
    s = (prompt_text or "").strip()
    if s and s[-1] in ".!?":
        return s + " "
    return s


def load_model_and_caches() -> None:
    global _model, _sample_rate, _loaded_at
    t0 = time.time()
    print(f"[TTS] Loading VoxCPM2 from {MODEL_ID}...", flush=True)
    _model = VoxCPM.from_pretrained(MODEL_ID, load_denoiser=False)
    _sample_rate = int(_model.tts_model.sample_rate)

    # 默认内置零样本音色（无需任何外部 wav 素材即可运行）
    _prompt_caches["default"] = None

    if TTS_REF_WAV and os.path.isfile(TTS_REF_WAV):
        if TTS_REF_TEXT:
            _prompt_caches["plume-male"] = _model.tts_model.build_prompt_cache(
                prompt_text=_ensure_trailing_space(TTS_REF_TEXT),
                prompt_wav_path=TTS_REF_WAV,
                reference_wav_path=TTS_REF_WAV,
                trim_silence_vad=False,
            )
        else:
            _prompt_caches["plume-male"] = _model.tts_model.build_prompt_cache(
                reference_wav_path=TTS_REF_WAV,
                trim_silence_vad=False,
            )
        print("[TTS] Cached custom primary voice: plume-male", flush=True)
    else:
        _prompt_caches["plume-male"] = None

    if TTS_EN_REF_WAV and os.path.isfile(TTS_EN_REF_WAV):
        if TTS_EN_REF_TEXT:
            _prompt_caches["plume-en"] = _model.tts_model.build_prompt_cache(
                prompt_text=_ensure_trailing_space(TTS_EN_REF_TEXT),
                prompt_wav_path=TTS_EN_REF_WAV,
                reference_wav_path=TTS_EN_REF_WAV,
                trim_silence_vad=False,
            )
        else:
            _prompt_caches["plume-en"] = _model.tts_model.build_prompt_cache(
                reference_wav_path=TTS_EN_REF_WAV,
                trim_silence_vad=False,
            )
        print("[TTS] Cached dedicated English voice: plume-en", flush=True)

    # 预热一次短调用
    warm_cache = _prompt_caches.get("plume-male")
    for _ in _model.tts_model.generate_with_prompt_cache_streaming(
        target_text="你好，语音服务已就绪。",
        prompt_cache=warm_cache,
        cfg_value=2.0,
        inference_timesteps=10,
        retry_badcase=False,
    ):
        pass
    _loaded_at = time.time()
    print(f"[TTS] Ready in {_loaded_at - t0:.2f}s (sr={_sample_rate}Hz, voices={list(_prompt_caches.keys())})", flush=True)


@app.on_event("startup")
def on_startup():
    load_model_and_caches()


class SpeechRequest(BaseModel):
    model: str = Field(default="voxcpm2")
    input: str = Field(..., min_length=1, max_length=12000)
    voice: str = Field(default="plume-male")
    response_format: str = Field(default="wav")  # wav | pcm
    stream: bool = Field(default=True)
    cfg_value: float = Field(default=2.0, ge=1.0, le=4.0)
    inference_timesteps: int = Field(default=10, ge=4, le=25)
    seed: Optional[int] = Field(default=42)


def _select_voice_and_params(req: SpeechRequest):
    pure_en = is_pure_english(req.input)
    short_en = is_short_english_phrase(req.input)

    effective_voice = req.voice or "plume-male"
    if pure_en and effective_voice in ("plume-male", "default", ""):
        if "plume-en" in _prompt_caches:
            effective_voice = "plume-en"
        elif _prompt_caches.get("plume-male") is not None and _prompt_caches["plume-male"].get("mode") in ("continuation", "ref_continuation"):
            # 若主音色为中文续写缓存且未配独立英文参考音频，纯英文孤立词切到 zero-shot 避免中文音素串味
            effective_voice = "default"

    cache = _prompt_caches.get(effective_voice, _prompt_caches.get("default"))

    cfg_val = req.cfg_value
    steps = req.inference_timesteps
    if pure_en:
        if short_en:
            steps = max(steps, 14)
            if abs(cfg_val - 2.0) < 1e-6:
                cfg_val = 2.2
        else:
            steps = max(steps, 12)
    return effective_voice, cache, cfg_val, steps, pure_en, short_en


def _iter_pcm_chunks(req: SpeechRequest, stop_event: threading.Event) -> Iterator[bytes]:
    assert _model is not None
    _, cache, cfg_val, steps, pure_en, short_en = _select_voice_and_params(req)
    segments = split_chunks(req.input)
    lead_pad_samples = int(_sample_rate * 0.04)
    tail_pad = bytes(int(_sample_rate * 0.04) * 2) if pure_en else b""

    with _gpu_lock:
        for seg_idx, seg in enumerate(segments):
            if stop_event.is_set():
                break
            target = prepare_segment_for_english(seg, short_en) if pure_en else seg
            if req.seed is not None:
                torch.manual_seed(req.seed + seg_idx)
            gen = _model.tts_model.generate_with_prompt_cache_streaming(
                target_text=target,
                prompt_cache=cache,
                cfg_value=cfg_val,
                inference_timesteps=steps,
                retry_badcase=False,
            )
            trim_leading = pure_en and seg_idx == 0
            speech_started = not trim_leading
            pre_ring = np.zeros(0, dtype=np.float32)
            try:
                for item in gen:
                    if stop_event.is_set():
                        break
                    wav_tensor = item[0] if isinstance(item, (tuple, list)) else item
                    arr = np.asarray(wav_tensor.detach().cpu().float().numpy(), dtype=np.float32).reshape(-1)
                    if arr.size == 0:
                        continue
                    if not speech_started:
                        hits = np.flatnonzero(np.abs(arr) >= 0.008)
                        if hits.size == 0:
                            pre_ring = np.concatenate([pre_ring, arr])[-lead_pad_samples:]
                            continue
                        first_idx = int(hits[0])
                        combined = np.concatenate([pre_ring, arr])
                        start = max(0, pre_ring.size + first_idx - lead_pad_samples)
                        arr = combined[start:]
                        speech_started = True
                    pcm = float_to_pcm16(arr)
                    if pcm:
                        yield pcm
                if not speech_started and pre_ring.size > 0 and not stop_event.is_set():
                    yield float_to_pcm16(pre_ring)
            finally:
                gen.close()
            if seg_idx + 1 < len(segments) and not stop_event.is_set():
                yield bytes(int(_sample_rate * 0.12) * 2)
        if tail_pad and not stop_event.is_set():
            yield tail_pad


@app.get("/health")
def health():
    vram_mib = round(torch.cuda.memory_allocated() / 1024**2, 1) if torch.cuda.is_available() else 0.0
    return {
        "ok": _model is not None,
        "version": "1.0.0",
        "model": MODEL_ID,
        "sample_rate": _sample_rate,
        "voices": list(_prompt_caches.keys()),
        "vram_alloc_mib": vram_mib,
        "uptime_s": round(time.time() - _loaded_at, 1) if _loaded_at else 0,
    }


@app.get("/v1/models")
def list_models():
    return {"object": "list", "data": [{"id": "voxcpm2", "object": "model", "owned_by": "plume-local"}]}


@app.get("/v1/voices")
def list_voices():
    return {"voices": [{"id": k, "ready": True} for k in _prompt_caches]}


@app.post("/v1/audio/speech")
async def create_speech(req: SpeechRequest):
    if _model is None:
        raise HTTPException(status_code=503, detail="TTS model not loaded")
    fmt = req.response_format.lower()
    if fmt not in ("pcm", "wav"):
        raise HTTPException(status_code=400, detail="Unsupported response_format; use pcm or wav")

    effective_voice, _, _, _, _, _ = _select_voice_and_params(req)
    headers = {
        "X-Audio-Sample-Rate": str(_sample_rate),
        "X-Audio-Channels": "1",
        "X-Audio-Format": "pcm_s16le",
        "X-Voice": effective_voice,
        "Cache-Control": "no-cache",
    }

    if not req.stream:
        stop_ev = threading.Event()
        pcm_all = b"".join(await asyncio.to_thread(lambda: list(_iter_pcm_chunks(req, stop_ev))))
        if fmt == "wav":
            body = make_wav_header(_sample_rate, 1, 16, len(pcm_all)) + pcm_all
            return StreamingResponse(iter([body]), media_type="audio/wav", headers=headers)
        return StreamingResponse(iter([pcm_all]), media_type="application/octet-stream", headers=headers)

    loop = asyncio.get_running_loop()
    q: asyncio.Queue = asyncio.Queue(maxsize=32)
    stop_ev = threading.Event()

    def producer():
        try:
            for chunk in _iter_pcm_chunks(req, stop_ev):
                asyncio.run_coroutine_threadsafe(q.put(chunk), loop).result()
        except Exception as exc:
            asyncio.run_coroutine_threadsafe(q.put(exc), loop).result()
        finally:
            asyncio.run_coroutine_threadsafe(q.put(None), loop).result()

    threading.Thread(target=producer, daemon=True).start()

    async def stream_body():
        try:
            if fmt == "wav":
                yield make_wav_header(_sample_rate, 1, 16, 0xFFFFFFFF)
            while True:
                item = await q.get()
                if item is None:
                    break
                if isinstance(item, Exception):
                    raise item
                yield item
        finally:
            stop_ev.set()

    media_type = "audio/wav" if fmt == "wav" else "application/octet-stream"
    return StreamingResponse(stream_body(), media_type=media_type, headers=headers)


if __name__ == "__main__":
    import uvicorn

    uvicorn.run(app, host=HOST, port=PORT, log_level="info")
