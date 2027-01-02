#!/usr/bin/env python3
"""Plume Voice 本地语音服务跨平台硬件准入体检脚本（零第三方依赖）。

用法：
    python3 check_hardware.py
    python3 check_hardware.py --json
    python3 check_hardware.py --lang en

退出码：
    0 - 硬件满足最低准入要求（可进行本地或混合部署）
    2 - 硬件不达标，硬性拒绝本地部署（请使用云端 API 或远程 GPU 服务器）
"""

from __future__ import annotations

import argparse
import ctypes
import json
import os
import platform
import re
import shutil
import subprocess
import sys
from dataclasses import asdict, dataclass, field
from typing import Any, Dict, List, Optional, Tuple

MIN_DISK_FREE_GB = 20.0

EXIT_OK = 0
EXIT_REJECTED = 2


@dataclass
class GPUInfo:
    vendor: str  # nvidia | amd | intel | apple | unknown
    name: str
    vram_gb: float = 0.0
    driver: str = ""
    cuda_version: str = ""


@dataclass
class HardwareSnapshot:
    os_name: str  # darwin | windows | linux
    arch: str  # arm64 | x86_64 | ...
    cpu_brand: str = ""
    ram_gb: float = 0.0
    disk_free_gb: float = 0.0
    gpus: List[GPUInfo] = field(default_factory=list)
    has_rocm_device: bool = False
    has_docker: bool = False
    has_nvidia_container_toolkit: bool = False
    has_wsl2: bool = False


@dataclass
class AssessmentResult:
    eligible: bool
    exit_code: int
    tier: str  # rejected | light_hybrid | standard | flagship | experimental_rocm
    tier_label_zh: str
    tier_label_en: str
    reason_zh: str
    reason_en: str
    recommended_profile: Dict[str, Any] = field(default_factory=dict)
    warnings_zh: List[str] = field(default_factory=list)
    warnings_en: List[str] = field(default_factory=list)
    next_steps_zh: List[str] = field(default_factory=list)
    next_steps_en: List[str] = field(default_factory=list)
    hardware: Dict[str, Any] = field(default_factory=dict)


def _run_cmd(args: List[str], timeout: float = 5.0) -> Tuple[int, str]:
    try:
        proc = subprocess.run(
            args,
            capture_output=True,
            text=True,
            timeout=timeout,
            check=False,
        )
        return proc.returncode, (proc.stdout or "").strip()
    except Exception:
        return -1, ""


def _normalize_os(raw: str) -> str:
    s = (raw or "").strip().lower()
    if s.startswith("darwin") or s == "macos":
        return "darwin"
    if s.startswith("win"):
        return "windows"
    if s.startswith("linux"):
        return "linux"
    return s or "unknown"


def _normalize_arch(raw: str) -> str:
    s = (raw or "").strip().lower()
    if s in ("arm64", "aarch64"):
        return "arm64"
    if s in ("x86_64", "amd64", "x64"):
        return "x86_64"
    return s or "unknown"


def parse_apple_silicon(cpu_brand: str) -> Tuple[Optional[int], str]:
    """解析 Apple Silicon 芯片代数与档位，返回 (gen_num, variant)。

    variant 为 'base' | 'pro' | 'max' | 'ultra' | ''。
    """
    if not cpu_brand:
        return None, ""
    m = re.search(r"\bapple\s+m(\d+)(?:\s+(pro|max|ultra))?\b", cpu_brand, re.IGNORECASE)
    if not m:
        m = re.search(r"\bm(\d+)(?:\s+(pro|max|ultra))?\b", cpu_brand, re.IGNORECASE)
    if not m:
        return None, ""
    gen = int(m.group(1))
    variant = (m.group(2) or "base").lower()
    return gen, variant


def _detect_ram_gb(os_name: str) -> float:
    if os_name == "darwin":
        rc, out = _run_cmd(["sysctl", "-n", "hw.memsize"])
        if rc == 0 and out.isdigit():
            return round(int(out) / (1024.0 ** 3), 1)
    elif os_name == "linux":
        try:
            with open("/proc/meminfo", "r", encoding="utf-8") as f:
                for line in f:
                    if line.startswith("MemTotal:"):
                        kb = int(line.split()[1])
                        return round(kb / (1024.0 ** 2), 1)
        except Exception:
            pass
    elif os_name == "windows":
        try:
            class MEMORYSTATUSEX(ctypes.Structure):
                _fields_ = [
                    ("dwLength", ctypes.c_ulong),
                    ("dwMemoryLoad", ctypes.c_ulong),
                    ("ullTotalPhys", ctypes.c_ulonglong),
                    ("ullAvailPhys", ctypes.c_ulonglong),
                    ("ullTotalPageFile", ctypes.c_ulonglong),
                    ("ullAvailPageFile", ctypes.c_ulonglong),
                    ("ullTotalVirtual", ctypes.c_ulonglong),
                    ("ullAvailVirtual", ctypes.c_ulonglong),
                    ("sullAvailExtendedVirtual", ctypes.c_ulonglong),
                ]

            stat = MEMORYSTATUSEX()
            stat.dwLength = ctypes.sizeof(MEMORYSTATUSEX)
            if ctypes.windll.kernel32.GlobalMemoryStatusEx(ctypes.byref(stat)):  # type: ignore[attr-defined]
                return round(stat.ullTotalPhys / (1024.0 ** 3), 1)
        except Exception:
            pass
        rc, out = _run_cmd(
            ["powershell", "-NoProfile", "-Command", "(Get-CimInstance Win32_ComputerSystem).TotalPhysicalMemory"]
        )
        if rc == 0 and out.strip().isdigit():
            return round(int(out.strip()) / (1024.0 ** 3), 1)
    return 0.0


def _detect_cpu_brand(os_name: str) -> str:
    if os_name == "darwin":
        rc, out = _run_cmd(["sysctl", "-n", "machdep.cpu.brand_string"])
        if rc == 0 and out:
            return out
    elif os_name == "linux":
        try:
            with open("/proc/cpuinfo", "r", encoding="utf-8") as f:
                for line in f:
                    if line.lower().startswith("model name"):
                        return line.split(":", 1)[1].strip()
        except Exception:
            pass
    elif os_name == "windows":
        rc, out = _run_cmd(
            ["powershell", "-NoProfile", "-Command", "(Get-CimInstance Win32_Processor | Select-Object -First 1).Name"]
        )
        if rc == 0 and out:
            return out
    return platform.processor() or ""


def _detect_nvidia_gpus() -> List[GPUInfo]:
    if not shutil.which("nvidia-smi"):
        return []
    rc, out = _run_cmd(
        [
            "nvidia-smi",
            "--query-gpu=name,memory.total,driver_version",
            "--format=csv,noheader,nounits",
        ]
    )
    if rc != 0 or not out:
        return []
    cuda_ver = ""
    rc2, out2 = _run_cmd(["nvidia-smi"])
    if rc2 == 0 and out2:
        m = re.search(r"CUDA Version:\s*([0-9.]+)", out2)
        if m:
            cuda_ver = m.group(1)
    gpus: List[GPUInfo] = []
    for line in out.splitlines():
        parts = [p.strip() for p in line.split(",")]
        if len(parts) < 2:
            continue
        name = parts[0]
        try:
            mem_mib = float(parts[1])
            vram_gb = round(mem_mib / 1024.0, 1)
        except ValueError:
            vram_gb = 0.0
        driver = parts[2] if len(parts) >= 3 else ""
        gpus.append(GPUInfo(vendor="nvidia", name=name, vram_gb=vram_gb, driver=driver, cuda_version=cuda_ver))
    return gpus


def _detect_amd_rocm_gpus_linux() -> Tuple[bool, List[GPUInfo]]:
    has_kfd = os.path.exists("/dev/kfd")
    gpus: List[GPUInfo] = []
    if not has_kfd:
        return False, gpus

    # 优先读取 rocm-smi JSON/文本显存，失败则退回 /sys/class/drm/*/device/mem_info_vram_total
    if shutil.which("rocm-smi"):
        rc, out = _run_cmd(["rocm-smi", "--showmeminfo", "vram", "--json"])
        if rc == 0 and out:
            try:
                data = json.loads(out)
                for card_key, info in data.items():
                    if not isinstance(info, dict):
                        continue
                    total_b = 0
                    for k, v in info.items():
                        if "total" in k.lower() and str(v).isdigit():
                            total_b = int(v)
                            break
                    if total_b > 0:
                        gpus.append(
                            GPUInfo(
                                vendor="amd",
                                name=f"AMD ROCm GPU ({card_key})",
                                vram_gb=round(total_b / (1024.0 ** 3), 1),
                            )
                        )
            except Exception:
                pass

    if not gpus:
        drm_root = "/sys/class/drm"
        if os.path.isdir(drm_root):
            for entry in sorted(os.listdir(drm_root)):
                if not re.match(r"^card\d+$", entry):
                    continue
                vram_file = os.path.join(drm_root, entry, "device", "mem_info_vram_total")
                if os.path.isfile(vram_file):
                    try:
                        with open(vram_file, "r", encoding="utf-8") as f:
                            total_b = int(f.read().strip())
                        if total_b > 0:
                            gpus.append(
                                GPUInfo(
                                    vendor="amd",
                                    name=f"AMD ROCm GPU ({entry})",
                                    vram_gb=round(total_b / (1024.0 ** 3), 1),
                                )
                            )
                    except Exception:
                        pass
    return has_kfd, gpus


def _detect_windows_other_gpus() -> List[GPUInfo]:
    rc, out = _run_cmd(
        [
            "powershell",
            "-NoProfile",
            "-Command",
            "Get-CimInstance Win32_VideoController | Select-Object Name,AdapterRAM | ConvertTo-Json -Compress",
        ]
    )
    if rc != 0 or not out:
        return []
    try:
        raw = json.loads(out)
        items = raw if isinstance(raw, list) else [raw]
    except Exception:
        return []
    gpus: List[GPUInfo] = []
    for item in items:
        if not isinstance(item, dict):
            continue
        name = str(item.get("Name") or "").strip()
        if not name:
            continue
        low = name.lower()
        if "nvidia" in low:
            vendor = "nvidia"
        elif "amd" in low or "radeon" in low:
            vendor = "amd"
        elif "intel" in low:
            vendor = "intel"
        else:
            vendor = "unknown"
        ram_b = item.get("AdapterRAM") or 0
        try:
            vram_gb = round(int(ram_b) / (1024.0 ** 3), 1) if int(ram_b) > 0 else 0.0
        except Exception:
            vram_gb = 0.0
        gpus.append(GPUInfo(vendor=vendor, name=name, vram_gb=vram_gb))
    return gpus


def detect_hardware(disk_path: str = ".") -> HardwareSnapshot:
    os_name = _normalize_os(platform.system())
    arch = _normalize_arch(platform.machine())
    cpu_brand = _detect_cpu_brand(os_name)
    ram_gb = _detect_ram_gb(os_name)

    try:
        usage = shutil.disk_usage(os.path.abspath(disk_path))
        disk_free_gb = round(usage.free / (1024.0 ** 3), 1)
    except Exception:
        disk_free_gb = 0.0

    gpus: List[GPUInfo] = []
    has_rocm = False
    has_docker = bool(shutil.which("docker"))
    has_nv_ctk = False
    has_wsl2 = False

    if os_name == "darwin":
        if arch == "arm64":
            gpus.append(GPUInfo(vendor="apple", name=cpu_brand or "Apple Silicon GPU", vram_gb=ram_gb))
    elif os_name == "windows":
        nv_gpus = _detect_nvidia_gpus()
        if nv_gpus:
            gpus.extend(nv_gpus)
        else:
            gpus.extend(_detect_windows_other_gpus())
        if shutil.which("wsl"):
            rc, _ = _run_cmd(["wsl", "--status"])
            has_wsl2 = rc == 0
    elif os_name == "linux":
        gpus.extend(_detect_nvidia_gpus())
        has_rocm, amd_gpus = _detect_amd_rocm_gpus_linux()
        gpus.extend(amd_gpus)
        has_nv_ctk = bool(
            shutil.which("nvidia-ctk")
            or shutil.which("nvidia-container-runtime")
            or os.path.exists("/usr/bin/nvidia-container-runtime")
        )

    return HardwareSnapshot(
        os_name=os_name,
        arch=arch,
        cpu_brand=cpu_brand,
        ram_gb=ram_gb,
        disk_free_gb=disk_free_gb,
        gpus=gpus,
        has_rocm_device=has_rocm,
        has_docker=has_docker,
        has_nvidia_container_toolkit=has_nv_ctk,
        has_wsl2=has_wsl2,
    )


def _cloud_fallback_steps_zh() -> List[str]:
    return [
        "打开 Plume「设置 › 插件 › 语音」，在顶部「快速配置预设」任选一个云端方案即可 1 分钟开箱使用：",
        "  • 云端 · 硅基流动（国内直连）：填入 API Key 即可使用 CosyVoice2 朗读 + SenseVoice 识别 + Qwen 精修；",
        "  • 云端 · OpenAI：填入 API Key 即可使用 gpt-4o-mini-tts + gpt-4o-mini-transcribe + gpt-4o-mini；",
        "  • 云端 · Groq 极速识别 + OpenAI 朗读：极低延迟高准确度组合；",
        "  • 远程 GPU 服务器：若有公司或云端 NVIDIA GPU 主机，可在该主机执行本 deploy 套件后将地址填入插件。",
    ]


def _cloud_fallback_steps_en() -> List[str]:
    return [
        "Open Plume Settings > Plugins > Voice and pick a Cloud Quick Preset to start in 1 minute:",
        "  • Cloud · OpenAI: paste your API Key for gpt-4o-mini-tts + gpt-4o-mini-transcribe + gpt-4o-mini;",
        "  • Cloud · SiliconFlow (China direct): CosyVoice2 TTS + SenseVoice STT + Qwen refine;",
        "  • Cloud · Groq STT + OpenAI TTS: ultra-low-latency transcription + natural speech;",
        "  • Remote GPU Server: deploy this kit on a remote NVIDIA GPU machine and point the plugin to it.",
    ]


def evaluate_hardware(snap: HardwareSnapshot, min_disk_gb: float = MIN_DISK_FREE_GB) -> AssessmentResult:
    os_name = _normalize_os(snap.os_name)
    arch = _normalize_arch(snap.arch)
    hw_dict = asdict(snap)

    # 1. 通用硬线：可用磁盘空间 < 20 GB 直接硬性拒绝
    if snap.disk_free_gb < min_disk_gb:
        return AssessmentResult(
            eligible=False,
            exit_code=EXIT_REJECTED,
            tier="rejected",
            tier_label_zh="不满足准入要求（磁盘空间不足）",
            tier_label_en="Rejected (Insufficient Disk Space)",
            reason_zh=(
                f"当前可用磁盘空间仅 {snap.disk_free_gb:.1f} GB，低于最低硬性要求 {min_disk_gb:.0f} GB"
                "（PyTorch 运行时 + ASR/TTS 模型权重至少需要 15–20 GB 空间）。"
            ),
            reason_en=(
                f"Available disk space is {snap.disk_free_gb:.1f} GB, below the mandatory minimum of {min_disk_gb:.0f} GB "
                "(PyTorch runtime + ASR/TTS model weights require at least 15-20 GB)."
            ),
            next_steps_zh=[
                f"清理磁盘至至少 {min_disk_gb:.0f} GB 可用空间后重新运行体检，或直接切换云端 API（零本地磁盘占用）：",
                *_cloud_fallback_steps_zh(),
            ],
            next_steps_en=[
                f"Free up at least {min_disk_gb:.0f} GB of disk space and re-run, or use Cloud APIs (zero local disk usage):",
                *_cloud_fallback_steps_en(),
            ],
            hardware=hw_dict,
        )

    # 2. macOS 分支
    if os_name == "darwin":
        if arch != "arm64":
            return AssessmentResult(
                eligible=False,
                exit_code=EXIT_REJECTED,
                tier="rejected",
                tier_label_zh="不满足准入要求（Intel Mac 仅支持云端）",
                tier_label_en="Rejected (Intel Mac - Cloud Only)",
                reason_zh=(
                    f"检测到 Intel Mac（架构 {arch}，{snap.cpu_brand or 'x86_64'}）。"
                    "Intel Mac 缺少 Apple Silicon MPS 加速与统一内存，无法流畅运行神经 TTS 与 ASR 模型，已硬性拦截本地部署。"
                ),
                reason_en=(
                    f"Detected Intel Mac ({arch}, {snap.cpu_brand or 'x86_64'}). "
                    "Without Apple Silicon MPS acceleration and unified memory, local neural TTS/ASR is blocked."
                ),
                next_steps_zh=_cloud_fallback_steps_zh(),
                next_steps_en=_cloud_fallback_steps_en(),
                hardware=hw_dict,
            )

        gen, variant = parse_apple_silicon(snap.cpu_brand)
        ram = snap.ram_gb

        if ram < 16.0:
            return AssessmentResult(
                eligible=False,
                exit_code=EXIT_REJECTED,
                tier="rejected",
                tier_label_zh="不满足准入要求（统一内存 < 16 GB）",
                tier_label_en="Rejected (Unified Memory < 16 GB)",
                reason_zh=(
                    f"检测到 {snap.cpu_brand or 'Apple Silicon'}，统一内存仅 {ram:.0f} GB（< 16 GB 硬性红线）。"
                    "加载本地神经语音模型会直接触发内存耗尽（OOM）导致整机卡死，已硬性拒绝本地部署。"
                ),
                reason_en=(
                    f"Detected {snap.cpu_brand or 'Apple Silicon'} with only {ram:.0f} GB unified memory (< 16 GB hard floor). "
                    "Running local neural voice models will OOM and freeze the machine."
                ),
                next_steps_zh=_cloud_fallback_steps_zh(),
                next_steps_en=_cloud_fallback_steps_en(),
                hardware=hw_dict,
            )

        # M1/M2/M3 基础款且统一内存 < 24 GB（如 16GB M1/M2/M3）硬性拒绝
        if gen is not None and gen <= 3 and variant == "base" and ram < 24.0:
            return AssessmentResult(
                eligible=False,
                exit_code=EXIT_REJECTED,
                tier="rejected",
                tier_label_zh="不满足准入要求（M1/M2/M3 基础款 < 24 GB）",
                tier_label_en="Rejected (Base M1/M2/M3 with < 24 GB RAM)",
                reason_zh=(
                    f"检测到 {snap.cpu_brand}（{ram:.0f} GB 统一内存）。M1/M2/M3 基础款在 16 GB 统一内存下内存带宽与 GPU 核心均不足以稳定承载本地全栈语音服务。"
                    "macOS 本地部署推荐 M4 及以上芯片，或 M1/M2/M3 Pro·Max·Ultra ≥ 32 GB 强配置。"
                ),
                reason_en=(
                    f"Detected {snap.cpu_brand} ({ram:.0f} GB unified memory). Base M1/M2/M3 with < 24 GB lacks sufficient memory bandwidth and GPU headroom for local deployment. "
                    "Recommended: M4+ or M1/M2/M3 Pro/Max/Ultra with >= 32 GB."
                ),
                next_steps_zh=_cloud_fallback_steps_zh(),
                next_steps_en=_cloud_fallback_steps_en(),
                hardware=hw_dict,
            )

        # 旗舰满血档：M3/M4/M5+ Max·Ultra ≥ 64 GB（或任意 ≥ 64 GB Max/Ultra）
        if (gen is None or gen >= 3) and variant in ("max", "ultra") and ram >= 64.0:
            return AssessmentResult(
                eligible=True,
                exit_code=EXIT_OK,
                tier="flagship",
                tier_label_zh="macOS 旗舰满血档（Apple Silicon MPS）",
                tier_label_en="macOS Flagship Tier (Apple Silicon MPS)",
                reason_zh=f"检测到 {snap.cpu_brand or 'Apple Silicon'}（{ram:.0f} GB 统一内存），显存带宽与内存余量极充足，可满血运行本地 TTS + STT + 本地大模型精修。",
                reason_en=f"Detected {snap.cpu_brand or 'Apple Silicon'} ({ram:.0f} GB unified memory). Ready for full local TTS + STT + local LLM refiner.",
                recommended_profile={
                    "device": "mps",
                    "stt_model": "Qwen/Qwen3-ASR-1.7B",
                    "tts_model": "openbmb/VoxCPM2",
                    "refine_mode": "local_or_cloud",
                    "mode": "all",
                },
                next_steps_zh=[
                    "运行 `bash deploy/install.sh --cn-mirror --start` 一键安装并启动本地 :8091 TTS 与 :8092 STT。",
                    "精修推荐对接本机 Ollama/MLX 强模型或云端 OpenAI/硅基流动 API 获取最高纠错准确度。",
                ],
                next_steps_en=[
                    "Run `bash deploy/install.sh --start` to install and launch local :8091 TTS & :8092 STT.",
                ],
                hardware=hw_dict,
            )

        # 标准本地全栈档：M4 及以上 ≥ 24 GB，或 M1/M2/M3 Pro·Max·Ultra ≥ 32 GB
        if ((gen is not None and gen >= 4 and ram >= 24.0) or (variant in ("pro", "max", "ultra") and ram >= 32.0)):
            return AssessmentResult(
                eligible=True,
                exit_code=EXIT_OK,
                tier="standard",
                tier_label_zh="macOS 标准本地全栈档（Apple Silicon MPS）",
                tier_label_en="macOS Standard Local Tier (Apple Silicon MPS)",
                reason_zh=f"检测到 {snap.cpu_brand or 'Apple Silicon'}（{ram:.0f} GB 统一内存），满足标准本地双引擎（TTS + STT）流畅运行要求。",
                reason_en=f"Detected {snap.cpu_brand or 'Apple Silicon'} ({ram:.0f} GB unified memory). Suitable for full local TTS + STT stack.",
                recommended_profile={
                    "device": "mps",
                    "stt_model": "Qwen/Qwen3-ASR-1.7B",
                    "tts_model": "openbmb/VoxCPM2",
                    "refine_mode": "cloud_recommended",
                    "mode": "all",
                },
                warnings_zh=[
                    "建议将智能纠错精修（STT_REFINE_URL）指向云端轻量强模型（如 gpt-4o-mini / 硅基流动 Qwen），避免再额外加载本地大语言模型占用统一内存。",
                ],
                warnings_en=[
                    "Point STT_REFINE_URL to a fast cloud LLM to keep unified memory headroom comfortable.",
                ],
                next_steps_zh=[
                    "运行 `bash deploy/install.sh --cn-mirror --start` 一键安装并启动本地语音服务。",
                ],
                next_steps_en=[
                    "Run `bash deploy/install.sh --start` to install and launch local voice services.",
                ],
                hardware=hw_dict,
            )

        # M1/M2/M3 Pro·Max 16-24GB 或 M1/M2/M3 基础款 24GB 或 M4+ 16GB：轻量混合档
        # 注意：M1/M2/M3 非 Pro/Max/Ultra 且 >=24GB 或 M1-M3 Pro <32GB 亦归入轻量混合档并附强提醒；M4+ 16GB 为标准轻量混合档
        if gen is not None and gen >= 4 and ram >= 16.0:
            return AssessmentResult(
                eligible=True,
                exit_code=EXIT_OK,
                tier="light_hybrid",
                tier_label_zh="macOS 轻量混合档（M4+ 16 GB，建议单引擎/轻量模型 + 云端精修）",
                tier_label_en="macOS Light Hybrid Tier (M4+ 16 GB)",
                reason_zh=(
                    f"检测到 {snap.cpu_brand}（{ram:.0f} GB 统一内存）。M4 及以上芯片能效较高，可在 16 GB 下以轻量混合档运行："
                    "建议本地仅运行单引擎（如只启 STT 用 Qwen3-ASR-0.6B，或只启 TTS）并把精修交给云端 API，避免同时常驻双大模型触发内存交换。"
                ),
                reason_en=(
                    f"Detected {snap.cpu_brand} ({ram:.0f} GB unified memory). Eligible for Light Hybrid mode: "
                    "run a single local engine (or Qwen3-ASR-0.6B) + cloud refiner to avoid memory swapping."
                ),
                recommended_profile={
                    "device": "mps",
                    "stt_model": "Qwen/Qwen3-ASR-0.6B",
                    "tts_model": "openbmb/VoxCPM2",
                    "refine_mode": "cloud_required",
                    "mode": "stt",
                },
                warnings_zh=[
                    "16 GB 统一内存不建议同时常驻 1.7B ASR + VoxCPM2 + 本地 LLM，推荐 `--mode stt` 或搭配云端 TTS/精修。",
                ],
                warnings_en=[
                    "Do not run 1.7B ASR + VoxCPM2 + local LLM simultaneously on 16 GB RAM; use single-engine + cloud refiner.",
                ],
                next_steps_zh=[
                    "推荐轻量启动：`bash deploy/install.sh --cn-mirror --mode stt --start`（或只装 `--mode tts`），并在 `.env` 配置云端精修 API。",
                ],
                next_steps_en=[
                    "Recommended: `bash deploy/install.sh --mode stt --start` and configure a cloud refiner in `.env`.",
                ],
                hardware=hw_dict,
            )

        # 其余 M1/M2/M3 Pro/Max < 32GB 或 M1/M2/M3 基础款 >= 24GB -> 轻量混合档（强提醒建议 32GB+ 或云端）
        if gen is not None and gen <= 3 and ((variant in ("pro", "max", "ultra") and ram < 32.0) or (variant == "base" and ram >= 24.0)):
            return AssessmentResult(
                eligible=True,
                exit_code=EXIT_OK,
                tier="light_hybrid",
                tier_label_zh="macOS 轻量混合档（建议单引擎 + 云端精修）",
                tier_label_en="macOS Light Hybrid Tier (Single Engine + Cloud Refiner)",
                reason_zh=(
                    f"检测到 {snap.cpu_brand}（{ram:.0f} GB 统一内存）。未达 M1–M3 Pro/Max/Ultra ≥ 32 GB 标准全栈档，"
                    "仅建议以轻量混合档运行单引擎（推荐 STT 用 Qwen3-ASR-0.6B + 云端精修），若追求免折腾全功能更推荐直接走云端 API。"
                ),
                reason_en=(
                    f"Detected {snap.cpu_brand} ({ram:.0f} GB). Below the 32 GB standard tier for M1-M3 Pro/Max/Ultra; "
                    "only Light Hybrid single-engine + cloud refiner is recommended."
                ),
                recommended_profile={
                    "device": "mps",
                    "stt_model": "Qwen/Qwen3-ASR-0.6B",
                    "tts_model": "openbmb/VoxCPM2",
                    "refine_mode": "cloud_required",
                    "mode": "stt",
                },
                warnings_zh=[
                    "M1/M2/M3 建议 ≥ 32 GB 统一内存再开启双引擎全栈；当前配置若同时跑 TTS + STT 可能出现明显内存压力。",
                ],
                warnings_en=[
                    "32 GB+ unified memory is recommended for dual-engine local hosting on M1-M3.",
                ],
                next_steps_zh=[
                    "轻量混合启动：`bash deploy/install.sh --cn-mirror --mode stt --start`；或直接使用 Plume 设置页云端预设。",
                ],
                next_steps_en=[
                    "Run `bash deploy/install.sh --mode stt --start` or use a Cloud Preset in Plume Settings.",
                ],
                hardware=hw_dict,
            )

        # 未识别到具体 Apple Silicon 型号但确为 arm64 且 >= 24GB
        if ram >= 24.0:
            return AssessmentResult(
                eligible=True,
                exit_code=EXIT_OK,
                tier="standard",
                tier_label_zh="macOS 标准本地全栈档（Apple Silicon MPS）",
                tier_label_en="macOS Standard Local Tier (Apple Silicon MPS)",
                reason_zh=f"检测到 Apple Silicon arm64（{ram:.0f} GB 统一内存），可运行标准本地语音服务。",
                reason_en=f"Detected Apple Silicon arm64 ({ram:.0f} GB unified memory).",
                recommended_profile={
                    "device": "mps",
                    "stt_model": "Qwen/Qwen3-ASR-1.7B",
                    "tts_model": "openbmb/VoxCPM2",
                    "refine_mode": "cloud_recommended",
                    "mode": "all",
                },
                next_steps_zh=["运行 `bash deploy/install.sh --cn-mirror --start` 一键安装并启动。"],
                next_steps_en=["Run `bash deploy/install.sh --start` to install and start."],
                hardware=hw_dict,
            )

        return AssessmentResult(
            eligible=False,
            exit_code=EXIT_REJECTED,
            tier="rejected",
            tier_label_zh="不满足准入要求（macOS 芯片与内存未达标）",
            tier_label_en="Rejected (macOS Spec Below Floor)",
            reason_zh=f"检测到 {snap.cpu_brand or 'macOS arm64'}（{ram:.0f} GB），未能确认达到 M4+ 16 GB 或 Pro/Max/Ultra 强配置要求，已拦截本地部署。",
            reason_en=f"Detected {snap.cpu_brand or 'macOS arm64'} ({ram:.0f} GB), below local deployment requirements.",
            next_steps_zh=_cloud_fallback_steps_zh(),
            next_steps_en=_cloud_fallback_steps_en(),
            hardware=hw_dict,
        )

    # 3. Windows 分支
    if os_name == "windows":
        nv_gpus = [g for g in snap.gpus if g.vendor == "nvidia"]
        if not nv_gpus:
            gpu_names = ", ".join(g.name for g in snap.gpus) if snap.gpus else "无独立 GPU（纯 CPU）"
            return AssessmentResult(
                eligible=False,
                exit_code=EXIT_REJECTED,
                tier="rejected",
                tier_label_zh="不满足准入要求（Windows 缺少 NVIDIA 独立显卡）",
                tier_label_en="Rejected (No NVIDIA GPU on Windows)",
                reason_zh=(
                    f"检测到当前显卡：{gpu_names}。Windows 平台下仅 CPU、Intel 核显或 AMD 显卡缺少成熟稳定的消费级 CUDA 语音推理生态，"
                    "强行运行会极度卡顿或报错，已硬性拒绝本地部署。"
                ),
                reason_en=(
                    f"Detected GPUs: {gpu_names}. Windows local neural TTS/ASR strictly requires an NVIDIA CUDA GPU (>= 8 GB VRAM). "
                    "CPU / Intel iGPU / AMD GPUs on Windows are blocked."
                ),
                next_steps_zh=_cloud_fallback_steps_zh(),
                next_steps_en=_cloud_fallback_steps_en(),
                hardware=hw_dict,
            )

        best_nv = max(nv_gpus, key=lambda g: g.vram_gb)
        vram = best_nv.vram_gb
        if vram < 8.0:
            return AssessmentResult(
                eligible=False,
                exit_code=EXIT_REJECTED,
                tier="rejected",
                tier_label_zh="不满足准入要求（NVIDIA 显存 < 8 GB）",
                tier_label_en="Rejected (NVIDIA VRAM < 8 GB)",
                reason_zh=(
                    f"检测到 {best_nv.name}（显存 {vram:.1f} GB < 8 GB 硬性最低要求）。"
                    "显存不足以加载神经语音模型且极易 CUDA OOM，已硬性拒绝本地部署。"
                ),
                reason_en=(
                    f"Detected {best_nv.name} with {vram:.1f} GB VRAM (< 8 GB hard minimum). "
                    "Insufficient VRAM will cause CUDA OOM."
                ),
                next_steps_zh=_cloud_fallback_steps_zh(),
                next_steps_en=_cloud_fallback_steps_en(),
                hardware=hw_dict,
            )

        win_hint_zh = (
            "已检测到 WSL2，推荐使用 WSL2 + Docker Desktop（NVIDIA Container Toolkit）或原生 PowerShell CUDA 12.x 运行。"
            if snap.has_wsl2
            else "推荐直接执行 `deploy\\install.ps1` 安装原生 CUDA 12.x 虚拟环境，或启用 WSL2 + Docker Desktop 部署。"
        )
        win_hint_en = (
            "WSL2 detected. You can deploy via WSL2 + Docker Desktop or native PowerShell CUDA 12.x (`deploy\\install.ps1`)."
            if snap.has_wsl2
            else "Run `deploy\\install.ps1` for native CUDA 12.x venv, or enable WSL2 + Docker Desktop."
        )

        if vram >= 48.0:
            return AssessmentResult(
                eligible=True,
                exit_code=EXIT_OK,
                tier="flagship",
                tier_label_zh="Windows 旗舰满血档（NVIDIA ≥ 48 GB VRAM）",
                tier_label_en="Windows Flagship Tier (NVIDIA >= 48 GB VRAM)",
                reason_zh=f"检测到 {best_nv.name}（{vram:.1f} GB 显存），可满血同卡运行 VoxCPM2 TTS + Qwen3-ASR-1.7B + 本地大模型精修。",
                reason_en=f"Detected {best_nv.name} ({vram:.1f} GB VRAM). Ready for flagship local TTS + STT + local LLM refiner.",
                recommended_profile={
                    "device": "cuda",
                    "stt_model": "Qwen/Qwen3-ASR-1.7B",
                    "tts_model": "openbmb/VoxCPM2",
                    "refine_mode": "local_or_cloud",
                    "mode": "all",
                },
                next_steps_zh=[win_hint_zh, "执行 `powershell -ExecutionPolicy Bypass -File deploy\\install.ps1 -CnMirror -Start`。"],
                next_steps_en=[win_hint_en, "Run `powershell -ExecutionPolicy Bypass -File deploy\\install.ps1 -Start`."],
                hardware=hw_dict,
            )

        if vram >= 16.0:
            return AssessmentResult(
                eligible=True,
                exit_code=EXIT_OK,
                tier="standard",
                tier_label_zh="Windows 标准本地全栈档（NVIDIA 16–32 GB VRAM）",
                tier_label_en="Windows Standard Local Tier (NVIDIA 16-32 GB VRAM)",
                reason_zh=f"检测到 {best_nv.name}（{vram:.1f} GB 显存），可稳定流畅同卡运行本地 TTS（VoxCPM2）+ STT（Qwen3-ASR-1.7B）。",
                reason_en=f"Detected {best_nv.name} ({vram:.1f} GB VRAM). Ready for standard local TTS + STT stack.",
                recommended_profile={
                    "device": "cuda",
                    "stt_model": "Qwen/Qwen3-ASR-1.7B",
                    "tts_model": "openbmb/VoxCPM2",
                    "refine_mode": "cloud_recommended",
                    "mode": "all",
                },
                warnings_zh=["建议智能纠错精修指向云端 API（如 gpt-4o-mini / 硅基流动），避免再塞本地 LLM 挤占显存。"],
                warnings_en=["Use a fast cloud LLM for transcript refinement to preserve VRAM headroom."],
                next_steps_zh=[win_hint_zh, "执行 `powershell -ExecutionPolicy Bypass -File deploy\\install.ps1 -CnMirror -Start`。"],
                next_steps_en=[win_hint_en, "Run `powershell -ExecutionPolicy Bypass -File deploy\\install.ps1 -Start`."],
                hardware=hw_dict,
            )

        # 8 <= vram < 16
        return AssessmentResult(
            eligible=True,
            exit_code=EXIT_OK,
            tier="light_hybrid",
            tier_label_zh="Windows 轻量混合档（NVIDIA 8–12 GB VRAM）",
            tier_label_en="Windows Light Hybrid Tier (NVIDIA 8-12 GB VRAM)",
            reason_zh=(
                f"检测到 {best_nv.name}（{vram:.1f} GB 显存）。显存处于 8–12 GB 区间，同时常驻 VoxCPM2 + Qwen3-ASR-1.7B 容易 OOM；"
                "推荐轻量混合档：本地只启单引擎（或 Qwen3-ASR-0.6B）+ 云端精修 API。"
            ),
            reason_en=(
                f"Detected {best_nv.name} ({vram:.1f} GB VRAM). Running both full engines simultaneously risks CUDA OOM; "
                "use Light Hybrid mode (single local engine / Qwen3-ASR-0.6B + cloud refiner)."
            ),
            recommended_profile={
                "device": "cuda",
                "stt_model": "Qwen/Qwen3-ASR-0.6B",
                "tts_model": "openbmb/VoxCPM2",
                "refine_mode": "cloud_required",
                "mode": "stt",
            },
            warnings_zh=[
                "8–12 GB 显存切勿同时加载 1.7B ASR + VoxCPM2 + 本地 LLM；建议 `-Mode stt` 或 `-Mode tts`，另一端走云端 API。",
            ],
            warnings_en=[
                "Avoid loading full ASR + VoxCPM2 + local LLM together on 8-12 GB VRAM; run `-Mode stt` or `-Mode tts`.",
            ],
            next_steps_zh=[win_hint_zh, "轻量启动：`powershell -ExecutionPolicy Bypass -File deploy\\install.ps1 -CnMirror -Mode stt -Start`。"],
            next_steps_en=[win_hint_en, "Run `powershell -ExecutionPolicy Bypass -File deploy\\install.ps1 -Mode stt -Start`."],
            hardware=hw_dict,
        )

    # 4. Linux 分支
    if os_name == "linux":
        nv_gpus = [g for g in snap.gpus if g.vendor == "nvidia"]
        amd_gpus = [g for g in snap.gpus if g.vendor == "amd"]

        if nv_gpus:
            best_nv = max(nv_gpus, key=lambda g: g.vram_gb)
            vram = best_nv.vram_gb
            if vram < 8.0:
                return AssessmentResult(
                    eligible=False,
                    exit_code=EXIT_REJECTED,
                    tier="rejected",
                    tier_label_zh="不满足准入要求（Linux NVIDIA 显存 < 8 GB）",
                    tier_label_en="Rejected (Linux NVIDIA VRAM < 8 GB)",
                    reason_zh=f"检测到 {best_nv.name}（{vram:.1f} GB < 8 GB 硬性最低要求），已硬性拒绝本地部署。",
                    reason_en=f"Detected {best_nv.name} ({vram:.1f} GB VRAM < 8 GB hard minimum).",
                    next_steps_zh=_cloud_fallback_steps_zh(),
                    next_steps_en=_cloud_fallback_steps_en(),
                    hardware=hw_dict,
                )

            docker_tip_zh = (
                "已检测到 Docker + NVIDIA Container Toolkit，可直接 `docker compose -f deploy/docker-compose.yml up -d` 启动。"
                if (snap.has_docker and snap.has_nvidia_container_toolkit)
                else "推荐使用 `bash deploy/install.sh --cn-mirror --start` 通过原生 CUDA 虚拟环境安装（如需 Docker 请先装 NVIDIA Container Toolkit）。"
            )
            docker_tip_en = (
                "Docker + NVIDIA Container Toolkit detected. You can run `docker compose -f deploy/docker-compose.yml up -d`."
                if (snap.has_docker and snap.has_nvidia_container_toolkit)
                else "Run `bash deploy/install.sh --start` for native CUDA venv (or install NVIDIA Container Toolkit for Docker)."
            )

            if vram >= 48.0:
                return AssessmentResult(
                    eligible=True,
                    exit_code=EXIT_OK,
                    tier="flagship",
                    tier_label_zh="Linux 旗舰满血档（NVIDIA ≥ 48 GB VRAM）",
                    tier_label_en="Linux Flagship Tier (NVIDIA >= 48 GB VRAM)",
                    reason_zh=f"检测到 {best_nv.name}（{vram:.1f} GB 显存），可满血运行全套语音服务与同卡大模型精修。",
                    reason_en=f"Detected {best_nv.name} ({vram:.1f} GB VRAM). Ready for flagship full-stack voice + local LLM refiner.",
                    recommended_profile={
                        "device": "cuda",
                        "stt_model": "Qwen/Qwen3-ASR-1.7B",
                        "tts_model": "openbmb/VoxCPM2",
                        "refine_mode": "local_or_cloud",
                        "mode": "all",
                    },
                    next_steps_zh=[docker_tip_zh, "原生一键安装：`bash deploy/install.sh --cn-mirror --start`。"],
                    next_steps_en=[docker_tip_en, "Native install: `bash deploy/install.sh --start`."],
                    hardware=hw_dict,
                )

            if vram >= 16.0:
                return AssessmentResult(
                    eligible=True,
                    exit_code=EXIT_OK,
                    tier="standard",
                    tier_label_zh="Linux 标准本地全栈档（NVIDIA 16–32 GB VRAM）",
                    tier_label_en="Linux Standard Local Tier (NVIDIA 16-32 GB VRAM)",
                    reason_zh=f"检测到 {best_nv.name}（{vram:.1f} GB 显存），可稳定流畅运行本地 TTS + STT 全栈。",
                    reason_en=f"Detected {best_nv.name} ({vram:.1f} GB VRAM). Ready for standard local TTS + STT stack.",
                    recommended_profile={
                        "device": "cuda",
                        "stt_model": "Qwen/Qwen3-ASR-1.7B",
                        "tts_model": "openbmb/VoxCPM2",
                        "refine_mode": "cloud_recommended",
                        "mode": "all",
                    },
                    warnings_zh=["建议智能精修走云端 API 或单独的推理节点，为语音双引擎保留充足显存余量。"],
                    warnings_en=["Point STT_REFINE_URL to a cloud or separate LLM service to preserve VRAM."],
                    next_steps_zh=[docker_tip_zh, "原生一键安装：`bash deploy/install.sh --cn-mirror --start`。"],
                    next_steps_en=[docker_tip_en, "Native install: `bash deploy/install.sh --start`."],
                    hardware=hw_dict,
                )

            return AssessmentResult(
                eligible=True,
                exit_code=EXIT_OK,
                tier="light_hybrid",
                tier_label_zh="Linux 轻量混合档（NVIDIA 8–12 GB VRAM）",
                tier_label_en="Linux Light Hybrid Tier (NVIDIA 8-12 GB VRAM)",
                reason_zh=f"检测到 {best_nv.name}（{vram:.1f} GB 显存），建议以轻量混合档运行单引擎（或 Qwen3-ASR-0.6B）+ 云端精修防 OOM。",
                reason_en=f"Detected {best_nv.name} ({vram:.1f} GB VRAM). Recommended: single local engine + cloud refiner to prevent OOM.",
                recommended_profile={
                    "device": "cuda",
                    "stt_model": "Qwen/Qwen3-ASR-0.6B",
                    "tts_model": "openbmb/VoxCPM2",
                    "refine_mode": "cloud_required",
                    "mode": "stt",
                },
                warnings_zh=["8–12 GB 显存不建议同卡同时常驻双大模型，推荐 `--mode stt` 或 `--mode tts` 并搭配云端精修。"],
                warnings_en=["Use `--mode stt` or `--mode tts` with a cloud refiner on 8-12 GB VRAM."],
                next_steps_zh=[docker_tip_zh, "轻量启动：`bash deploy/install.sh --cn-mirror --mode stt --start`。"],
                next_steps_en=[docker_tip_en, "Run `bash deploy/install.sh --mode stt --start`."],
                hardware=hw_dict,
            )

        # AMD ROCm 分支（仅 Linux 存在 /dev/kfd）
        if snap.has_rocm_device or amd_gpus:
            best_amd = max(amd_gpus, key=lambda g: g.vram_gb) if amd_gpus else GPUInfo("amd", "AMD ROCm GPU", 0.0)
            if best_amd.vram_gb >= 16.0:
                return AssessmentResult(
                    eligible=True,
                    exit_code=EXIT_OK,
                    tier="experimental_rocm",
                    tier_label_zh="Linux AMD ROCm 实验性支持档（≥ 16 GB VRAM）",
                    tier_label_en="Linux AMD ROCm Experimental Tier (>= 16 GB VRAM)",
                    reason_zh=(
                        f"检测到 Linux AMD ROCm 设备 {best_amd.name}（{best_amd.vram_gb:.1f} GB 显存，`/dev/kfd` 就绪）。"
                        "允许以实验性 ROCm 模式部署，需安装对应版本的 PyTorch ROCm 轮子。"
                    ),
                    reason_en=(
                        f"Detected Linux AMD ROCm GPU {best_amd.name} ({best_amd.vram_gb:.1f} GB VRAM, /dev/kfd ready). "
                        "Eligible under Experimental ROCm mode (requires ROCm PyTorch wheels)."
                    ),
                    recommended_profile={
                        "device": "cuda",  # PyTorch ROCm 复用 torch.cuda 接口
                        "rocm": True,
                        "stt_model": "Qwen/Qwen3-ASR-1.7B",
                        "tts_model": "openbmb/VoxCPM2",
                        "refine_mode": "cloud_recommended",
                        "mode": "all",
                    },
                    warnings_zh=[
                        "ROCm 为实验性支持：部分 Triton/SDPA 算子视显卡架构（RDNA3/CDNA）可能需设置 `HSA_OVERRIDE_GFX_VERSION`。",
                        "如遇兼容问题，随时可切换 Plume 插件设置页的云端 API 预设。",
                    ],
                    warnings_en=[
                        "ROCm support is experimental; RDNA3/CDNA cards may need `HSA_OVERRIDE_GFX_VERSION`.",
                    ],
                    next_steps_zh=["运行 `bash deploy/install.sh --cn-mirror --rocm --start` 安装 ROCm 版依赖并启动。"],
                    next_steps_en=["Run `bash deploy/install.sh --rocm --start` to install ROCm wheels and start."],
                    hardware=hw_dict,
                )
            return AssessmentResult(
                eligible=False,
                exit_code=EXIT_REJECTED,
                tier="rejected",
                tier_label_zh="不满足准入要求（AMD ROCm 显存 < 16 GB）",
                tier_label_en="Rejected (AMD ROCm VRAM < 16 GB)",
                reason_zh=(
                    f"检测到 AMD ROCm 设备 {best_amd.name}（显存 {best_amd.vram_gb:.1f} GB < 16 GB ROCm 最低准入要求），已硬性拒绝本地部署。"
                ),
                reason_en=f"Detected AMD ROCm GPU {best_amd.name} ({best_amd.vram_gb:.1f} GB VRAM < 16 GB ROCm floor).",
                next_steps_zh=_cloud_fallback_steps_zh(),
                next_steps_en=_cloud_fallback_steps_en(),
                hardware=hw_dict,
            )

        # Linux 无独立 GPU（纯 CPU 服务器/云主机）
        return AssessmentResult(
            eligible=False,
            exit_code=EXIT_REJECTED,
            tier="rejected",
            tier_label_zh="不满足准入要求（Linux 无独立 GPU，禁止纯 CPU 硬扛）",
            tier_label_en="Rejected (CPU-only Linux Host)",
            reason_zh=(
                "未检测到可用 NVIDIA CUDA GPU 或 ≥ 16 GB 的 AMD ROCm GPU。"
                "纯 CPU 服务器推理神经 TTS（VoxCPM2）与 ASR（Qwen3-ASR）延迟极高（单句 15–60 秒）且吃满全部 CPU，已硬性拒绝本地部署。"
            ),
            reason_en=(
                "No supported NVIDIA CUDA GPU or >= 16 GB AMD ROCm GPU found. "
                "CPU-only hosts cannot run neural TTS/ASR interactively and are strictly blocked."
            ),
            next_steps_zh=_cloud_fallback_steps_zh(),
            next_steps_en=_cloud_fallback_steps_en(),
            hardware=hw_dict,
        )

    # 未知系统兜底拒绝
    return AssessmentResult(
        eligible=False,
        exit_code=EXIT_REJECTED,
        tier="rejected",
        tier_label_zh=f"不满足准入要求（不支持的操作系统：{snap.os_name}）",
        tier_label_en=f"Rejected (Unsupported OS: {snap.os_name})",
        reason_zh=f"当前操作系统 {snap.os_name} ({arch}) 不在本地语音部署支持范围内，请直接使用云端 API。",
        reason_en=f"Unsupported OS {snap.os_name} ({arch}). Please use Cloud APIs.",
        next_steps_zh=_cloud_fallback_steps_zh(),
        next_steps_en=_cloud_fallback_steps_en(),
        hardware=hw_dict,
    )


def format_report(res: AssessmentResult, lang: str = "zh") -> str:
    hw = res.hardware
    gpus = hw.get("gpus") or []
    gpu_desc = ", ".join(
        f"{g['name']} ({g['vram_gb']:.1f} GB)" if g.get("vram_gb") else g["name"] for g in gpus
    ) or ("无 / None" if lang == "zh" else "None")

    lines: List[str] = []
    if lang == "en":
        status = "PASS" if res.eligible else "REJECTED (LOCAL DEPLOY BLOCKED)"
        lines.append("=" * 68)
        lines.append(f" Plume Voice Local Deployment Hardware Check  [{status}]")
        lines.append("=" * 68)
        lines.append(f" OS / Arch : {hw.get('os_name')} / {hw.get('arch')}")
        lines.append(f" CPU       : {hw.get('cpu_brand') or 'Unknown'}")
        lines.append(f" RAM       : {hw.get('ram_gb', 0):.1f} GB")
        lines.append(f" GPU       : {gpu_desc}")
        lines.append(f" Free Disk : {hw.get('disk_free_gb', 0):.1f} GB (min {MIN_DISK_FREE_GB:.0f} GB)")
        lines.append("-" * 68)
        lines.append(f" Verdict   : {res.tier_label_en}")
        lines.append(f" Detail    : {res.reason_en}")
        if res.warnings_en:
            lines.append("\n Notes:")
            for w in res.warnings_en:
                lines.append(f"  ! {w}")
        if res.next_steps_en:
            lines.append("\n Recommended Next Steps:")
            for s in res.next_steps_en:
                lines.append(f"  {s}")
        lines.append("=" * 68)
    else:
        status = "通过 · 允许本地部署" if res.eligible else "硬性拒绝 · 不建议/拦截本地部署"
        lines.append("=" * 68)
        lines.append(f" Plume 语音本地部署硬件准入体检  [{status}]")
        lines.append("=" * 68)
        lines.append(f" 系统 / 架构 : {hw.get('os_name')} / {hw.get('arch')}")
        lines.append(f" 处理器      : {hw.get('cpu_brand') or '未知'}")
        lines.append(f" 物理内存    : {hw.get('ram_gb', 0):.1f} GB")
        lines.append(f" 显卡设备    : {gpu_desc}")
        lines.append(f" 可用磁盘    : {hw.get('disk_free_gb', 0):.1f} GB（最低要求 {MIN_DISK_FREE_GB:.0f} GB）")
        lines.append("-" * 68)
        lines.append(f" 评估结论    : {res.tier_label_zh}")
        lines.append(f" 详细说明    : {res.reason_zh}")
        if res.warnings_zh:
            lines.append("\n 注意事项：")
            for w in res.warnings_zh:
                lines.append(f"  ! {w}")
        if res.next_steps_zh:
            lines.append("\n 推荐下一步：")
            for s in res.next_steps_zh:
                lines.append(f"  {s}")
        lines.append("=" * 68)
    return "\n".join(lines)


def main(argv: Optional[List[str]] = None) -> int:
    parser = argparse.ArgumentParser(description="Plume Voice 本地部署硬件准入体检工具")
    parser.add_argument("--json", action="store_true", dest="as_json", help="输出结构化 JSON 结果")
    parser.add_argument("--lang", choices=["zh", "en"], default="zh", help="终端报告语言（默认 zh）")
    parser.add_argument("--min-disk-gb", type=float, default=MIN_DISK_FREE_GB, help="最低磁盘可用空间（GB，默认 20）")
    parser.add_argument("--disk-path", default=".", help="用于检测剩余空间的目录路径")
    args = parser.parse_args(argv)

    snap = detect_hardware(disk_path=args.disk_path)
    res = evaluate_hardware(snap, min_disk_gb=args.min_disk_gb)

    if args.as_json:
        print(json.dumps(asdict(res), ensure_ascii=False, indent=2))
    else:
        print(format_report(res, lang=args.lang))
    return res.exit_code


if __name__ == "__main__":
    sys.exit(main())
