# 语音（`com.plumeai.voice`）

`com.plumeai.voice` 是 Plume 的官方纯 Go 外置语音插件（零第三方依赖、零 cgo、零 WebView），仅在安装启用后生效，停用或卸载后界面与对话零痕迹。支持**云端 API 一分钟开箱即用**，也支持**本地 / 私有 GPU 服务器一键部署**。

## 目录

- [1. 核心功能一览](#1-核心功能一览)
- [2. 先看这张表：我该选云端还是本地部署？](#2-先看这张表我该选云端还是本地部署)
- [3. 方案一：云端 API 配置（零硬件门槛，强烈推荐）](#3-方案一云端-api-配置零硬件门槛强烈推荐)
- [4. 方案二：本地 / 私有 GPU 一键部署](#4-方案二本地--私有-gpu-一键部署)
  - [4.1 没有 GPU / 硬件不达标怎么办？](#41-没有-gpu--硬件不达标怎么办)
- [5. 音色自定义、热词纠错与常见问题排障](#5-音色自定义热词纠错与常见问题排障)

---

## 1. 核心功能一览

- **AI 回复流式朗读与双层羽化高亮**：每条 AI 回复底部提供极简朗读按钮，边合成边播放，界面实时以双层羽化高亮跟踪朗读进度；支持点击或拖拽任意句子精准跳转播放位置，再点即暂停/继续，切点其他回复无缝切换。
- **不可读内容隐藏口播概括**：通过 `model.context` 引导模型为图片、表格、代码块与图表生成口语化概括，聊天界面由零 IPC `reply_transform` 全程隐藏标签，朗读时自然播报要点；历史消息自动清洗符号并兜底朗读。
- **单词卡（Flashcards）正反面与例句点播**：在背单词卡片正面词头、背面词头与英文例句旁自动呈现声波发音按钮；点击发音**绝不误触发翻卡**，切卡自动停播，内置短文本本地 LRU 缓存（同一单词二次点击 0ms 秒响），服务端专项优化英文单词发音杜绝吞首尾音与中式怪腔。
- **实时流式语音输入与智能纠错**：输入框右下角麦克风按钮与 `Ctrl+M` 快捷键即说即写；支持动态底噪自适应、防切头预录缓冲、带停顿逐字母拼写智能拼合（如慢速念 `V U E` → `Vue`、`u n d e r m i n e` → `undermine`）、同音技术术语与方言口音纠错（如 `React 和 View` → `React 和 Vue`、前端语境人名纠错）、中途改口自纠，并严格保留中英原语种（绝不私自英译中）。

---

## 2. 先看这张表：我该选云端还是本地部署？

神经语音合成（VoxCPM2）与高精度多方言识别（Qwen3-ASR）对显存/统一内存和算力要求很高。为避免低配设备安装耗时数十分钟后直接 OOM 卡死或单句等待数十秒，本插件的本地部署脚本内置**铁面硬件准入检查（`deploy/check_hardware.py`）**，不达标会**硬性拒绝**并引导改用云端 API。

| 平台 | 硬件配置 | 准入结论 | 推荐方案 |
| :--- | :--- | :--- | :--- |
| **所有平台** | 可用磁盘 `< 20 GB` | **硬性拒绝** | 清理磁盘至 ≥ 20 GB，或直接使用云端 API（零磁盘占用） |
| **macOS** | Intel Mac（`x86_64`） | **硬性拒绝** | **仅限云端 API**（缺少 Apple Silicon MPS 与统一内存） |
| **macOS** | Apple Silicon `< 16 GB` 统一内存（如 8 GB M1/M2/M3/M4） | **硬性拒绝** | **仅限云端 API**（加载模型必 OOM 卡死） |
| **macOS** | **M1 / M2 / M3 基础款 `< 24 GB`**（如 16 GB M1/M2/M3） | **硬性拒绝** | **推荐云端 API**（本地推荐 M4+ 或 M1–M3 Pro·Max·Ultra ≥ 32 GB） |
| **macOS** | **M4 及以上 `16 GB`**（或 M1–M3 Pro 18–24 GB） | **通过 · 轻量混合档** | 本地仅启单引擎（如 `Qwen3-ASR-0.6B`）+ **精修走云端 API** |
| **macOS** | **M4 及以上 `≥ 24 GB`** 或 **M1–M3 Pro·Max·Ultra `≥ 32 GB`** | **通过 · 标准全栈档** | 本地双引擎（VoxCPM2 + Qwen3-ASR-1.7B）+ 推荐云端精修 |
| **macOS** | **M3 / M4 / M5 Max·Ultra `≥ 64 GB`** | **通过 · 旗舰满血档** | 本地双引擎 + 本机大模型精修满血运行 |
| **Windows** | 纯 CPU / Intel 核显 / AMD 独显或核显 | **硬性拒绝** | **仅限云端 API 或连远程 GPU 服务器**（Windows 缺少稳定 CUDA 替代） |
| **Windows** | NVIDIA 独显 `< 8 GB` 显存（如 4 GB / 6 GB） | **硬性拒绝** | **仅限云端 API**（极易 CUDA OOM） |
| **Windows** | NVIDIA 独显 **`8–12 GB`** 显存（如 RTX 3060 / 4060） | **通过 · 轻量混合档** | 本地单引擎（或 `Qwen3-ASR-0.6B`）+ 云端精修防 OOM |
| **Windows** | NVIDIA 独显 **`16–32 GB`** 显存（RTX 4060 Ti 16G / 4080 / 4090 / 5080 / 5090） | **通过 · 标准全栈档** | 原生 CUDA 12.x 或 WSL2 + Docker 全栈流畅运行 |
| **Windows** | NVIDIA 独显 **`≥ 48 GB`** 显存 | **通过 · 旗舰满血档** | 同卡满血跑 TTS + STT + 本地大模型精修 |
| **Linux** | 无独立 GPU（纯 CPU 主机/云服务器） | **硬性拒绝** | **仅限云端 API 或挂载远程 GPU 节点**（禁止纯 CPU 硬扛） |
| **Linux** | NVIDIA GPU `< 8 GB` / AMD ROCm `< 16 GB` | **硬性拒绝** | **仅限云端 API** |
| **Linux** | NVIDIA **`8–12 GB` / `16–32 GB` / `≥ 48 GB`** | **分档通过** | 轻量混合档 / 标准全栈档 / 旗舰满血档（支持 Docker Compose & systemd） |
| **Linux** | AMD ROCm GPU（存在 `/dev/kfd` 且 **`≥ 16 GB`**） | **实验性通过** | 实验性 ROCm PyTorch 模式（`--rocm`），遇算子兼容问题可切云端 |

> **一句话选型建议**：普通轻薄本、办公电脑、无独立 NVIDIA 显卡用户，**直接看下面方案一（云端 API）**，1 分钟配好、效果顶级且零显存负担。

---

## 3. 方案一：云端 API 配置（零硬件门槛，强烈推荐）

插件已深度兼容 OpenAI 生态与主流国内云服务：
- **TTS 自动适配**：自动解析 `wav` 真实采样率与云端 `pcm@24000Hz`（避免旧版写死 48kHz 导致的 2 倍速尖细声）；
- **STT 自动降级**：若连接仅提供 HTTP 转写的云端服务，即使误选 WebSocket 也会自动无缝回落为 OpenAI 兼容 HTTP `POST /v1/audio/transcriptions`；
- **密钥隔离加密**：所有 API Key 均通过 Plume 宿主 `secrets.seal` 加密存储，应用预设时**绝不会覆盖你已保存的密钥**。

### 3.1 一分钟快速配置（内置快速预设）

1. 打开 Plume → **设置 › 插件 › 语音**；
2. 在页面顶部的 **「快速配置预设」** 下拉框中选择你手头有账号的服务商，点击 **「应用预设」**（自动填好接口地址、传输模式、格式、推荐模型与音色）；
3. 填入你的 **API Key**，点击 **「保存」** 并点一下 **「试听」** 即可完成！

### 3.2 主流云服务商参数速查表

| 方案 | 推荐人群 | TTS 地址 / 模型 / 音色 / 格式 | STT 地址 / 模式 / 模型 | 智能精修 LLM 地址 / 模型 |
| :--- | :--- | :--- | :--- | :--- |
| **硅基流动 SiliconFlow**（国内直连） | 国内网络、高性价比首选 | `https://api.siliconflow.cn/v1`<br>模型：`FunAudioLLM/CosyVoice2-0.5B`<br>音色：`FunAudioLLM/CosyVoice2-0.5B:alex`<br>格式：`auto`（自动 `wav` / `pcm`） | `https://api.siliconflow.cn/v1`<br>模式：`HTTP`<br>模型：`FunAudioLLM/SenseVoiceSmall` | `https://api.siliconflow.cn/v1`<br>模型：`Qwen/Qwen2.5-7B-Instruct` |
| **OpenAI 官方** | 海外网络 / 英文单词卡极致发音 | `https://api.openai.com/v1`<br>模型：`gpt-4o-mini-tts`（或 `tts-1`）<br>音色：`alloy`（或 `coral` / `verse`）<br>格式：`auto`（`pcm@24k` 或 `wav`） | `https://api.openai.com/v1`<br>模式：`HTTP`<br>模型：`gpt-4o-mini-transcribe`（或 `whisper-1`） | `https://api.openai.com/v1`<br>模型：`gpt-4o-mini` |
| **Groq 极速识别 + OpenAI 朗读** | 追求极速毫秒级语音转文字 | 同 OpenAI 配置 | `https://api.groq.com/openai/v1`<br>模式：`HTTP`<br>模型：`whisper-large-v3-turbo` | `https://api.groq.com/openai/v1`<br>模型：`llama-3.3-70b-versatile`（或 OpenAI `gpt-4o-mini`） |
| **阿里云百炼 DashScope / DeepSeek** | 已有国内大厂 API Key | 兼容 OpenAI `/v1/audio/speech` 的 TTS 服务（格式选 `wav` 最稳） | 兼容 `/v1/audio/transcriptions` 的 ASR 服务 | 百炼：`https://dashscope.aliyuncs.com/compatible-mode/v1`（`qwen-plus` / `qwen-turbo`）<br>DeepSeek：`https://api.deepseek.com/v1`（`deepseek-chat`） |
| **混合模式（本地语音 + 云端精修）** | 8–12 GB 显存 / M4 16 GB 用户 | 本地 `http://127.0.0.1:8091`（或云端 TTS） | 本地 `http://127.0.0.1:8092`（WS 流式，仅占 ~2–5 GB 显存） | 在 `deploy/server/.env` 中将 `STT_REFINE_URL` 指向硅基流动 / OpenAI / DeepSeek，不额外占本地显存 |

> **小提示**：如果不配置精修 LLM，STT 仍可正常工作，但开启一个快速中等模型（如 `gpt-4o-mini`、`Qwen2.5-7B-Instruct` 或本地高阶 Qwen 模型）能将同音技术词、方言口音、逐字母拼写还原与自纠准确度提升一个档次。

---

## 4. 方案二：本地 / 私有 GPU 一键部署

本插件目录下的 `deploy/` 提供了完全开源、零私有依赖的参考服务端与跨平台部署脚本：

```text
deploy/
├── check_hardware.py        # 跨平台硬件准入体检（退出码 0=通过，2=硬性拒绝）
├── test_check_hardware.py   # 硬件准入规则自动化单元测试（覆盖 20+ 平台边界）
├── install.sh               # macOS / Linux 一键体检、安装与启停脚本
├── install.ps1              # Windows PowerShell 一键体检、原生 CUDA / WSL2 Docker 脚本
├── Dockerfile               # NVIDIA CUDA 12.4 容器镜像定义
├── docker-compose.yml       # Linux / WSL2 双引擎 Docker Compose 编排
└── server/
    ├── stt_server.py        # Qwen3-ASR + 流式防回声守卫 + 智能精修服务端 (:8092)
    ├── tts_server.py        # VoxCPM2 流式 + 纯英文单词优化服务端 (:8091)
    ├── requirements.txt     # Python 核心依赖
    └── .env.example         # 环境变量配置模板
```

### 第一步：先跑一行硬件体检（必做）

进入本插件目录（克隆 `plume-plugins` 仓库后的 `plugins/com.plumeai.voice`）执行：

```bash
python3 deploy/check_hardware.py
```

- 终端输出 **`[通过 · 允许本地部署]`**（退出码 `0`）并显示推荐档位后再继续；
- 若输出 **`[硬性拒绝]`**（退出码 `2`），请勿强行折腾，直接转到 [3. 方案一：云端 API 配置](#3-方案一云端-api-配置零硬件门槛强烈推荐) 或 [4.1 没有 GPU / 硬件不达标怎么办？](#41-没有-gpu--硬件不达标怎么办)。

---

### macOS 部署指南（M4+ 及 M1–M3 Pro/Max/Ultra ≥ 32 GB）

```bash
# 1. 一键体检、创建独立虚拟环境、安装 MPS 版 PyTorch 并后台启动（国内建议加 --cn-mirror）
bash deploy/install.sh --cn-mirror --start

# 轻量混合档（如 M4 16 GB）建议仅启动单引擎，另一端与精修走云端 API：
bash deploy/install.sh --cn-mirror --mode stt --start

# 2. 查看首次模型下载与启动进度
tail -f deploy/.run/*.log

# 3. 健康检查（均返回 {"ok": true, ...} 即就绪）
curl -s http://127.0.0.1:8091/health
curl -s http://127.0.0.1:8092/health

# 停止后台服务
bash deploy/install.sh --stop
```

### Windows 部署指南（NVIDIA 独立显卡 ≥ 8 GB）

支持 **原生 CUDA 12.x** 与 **WSL2 + Docker Desktop** 两种方式，二选一即可：

```powershell
# 方式 A：原生 Windows PowerShell + CUDA 12.4 虚拟环境（国内推荐加 -CnMirror）
powershell -ExecutionPolicy Bypass -File deploy\install.ps1 -CnMirror -Start

# 8-12 GB 显存轻量混合档（避免双模型同卡 OOM，推荐仅启单引擎 + 云端精修）：
powershell -ExecutionPolicy Bypass -File deploy\install.ps1 -CnMirror -Mode stt -Start

# 方式 B：已安装 Docker Desktop（启用 WSL2 后端 + NVIDIA GPU 支持）一键容器化启动
powershell -ExecutionPolicy Bypass -File deploy\install.ps1 -CnMirror -UseDocker
```

### Linux 部署指南（NVIDIA CUDA / Docker Compose / AMD ROCm 实验性）

```bash
# 方式 A：原生一键脚本（自动检测 CUDA 与显存分档；国内加 --cn-mirror）
bash deploy/install.sh --cn-mirror --start

# 若为 Linux AMD ROCm GPU（/dev/kfd 且 >= 16 GB VRAM，实验性）：
bash deploy/install.sh --cn-mirror --rocm --start

# 方式 B：Docker Compose（需已安装 Docker + NVIDIA Container Toolkit）
cp deploy/server/.env.example deploy/server/.env
# 国内镜像加速可加环境变量：HF_ENDPOINT=https://hf-mirror.com PIP_INDEX_URL=https://pypi.tuna.tsinghua.edu.cn/simple
docker compose -f deploy/docker-compose.yml up -d --build
```

生产 Linux GPU 主机如需开机自启守护，可按以下最小 `systemd` 单元托管（路径替换为你的实际部署目录）：

```ini
[Unit]
Description=Plume Voice STT Service
After=network-online.target

[Service]
Type=simple
WorkingDirectory=/opt/plume-voice/deploy
EnvironmentFile=/opt/plume-voice/deploy/server/.env
ExecStart=/opt/plume-voice/deploy/.venv/bin/python /opt/plume-voice/deploy/server/stt_server.py
Restart=on-failure
RestartSec=3

[Install]
WantedBy=multi-user.target
```

服务就绪后，在 Plume **「设置 › 插件 › 语音」** 顶部快速预设选择 **「本地 / 私有 GPU 服务器」**，确认地址为 `http://127.0.0.1:8091`（TTS）与 `http://127.0.0.1:8092`（STT，WebSocket 流式）即可使用。

---

### 4.1 没有 GPU / 硬件不达标怎么办？

如果你运行体检脚本被硬性拒绝（例如 8 GB 内存 Mac、Intel Mac、无独显 Windows 轻薄本、AMD Windows 电脑、4–6 GB 老显卡或纯 CPU 服务器），**千万不要用 `--force` 硬扛**：

- **为什么拒绝**：VoxCPM2 与 Qwen3-ASR 属于十亿级参数神经语音模型，纯 CPU 推理一句话常需 20–60 秒并占满全部核心，8 GB 内存设备则会直接触发系统 Swap 冻结甚至被系统 OOM 强杀。
- **两条真正丝滑的出路**：
  1. **首选 · 直接配云端 API**：按 [第 3 节](#3-方案一云端-api-配置零硬件门槛强烈推荐) 在插件设置页选「硅基流动」或「OpenAI」，无需下载任何模型、不占风扇和电量，日常重度使用每月成本极低且秒级响应。
  2. **进阶 · 远端 GPU 托管**：如果你有公司内网 GPU 服务器、家中带 NVIDIA 独显的台式机，或按小时租用的云端 GPU 实例，只需在**那台 GPU 机器**上跑 `deploy/install.sh` 或 `docker compose`，再通过 Tailscale / WireGuard / SSH 端口转发（例如 `ssh -L 8091:127.0.0.1:8091 -L 8092:127.0.0.1:8092 <gpu-host>`）把 `:8091` 与 `:8092` 映射回本机，你的轻薄本即可零负载享受顶级私有 GPU 语音！

---

## 5. 音色自定义、热词纠错与常见问题排障

### 5.1 自定义专属音色（本地 VoxCPM2）

本地 `tts_server.py` 不配参考音频即可 zero-shot 直接发声；若想克隆专属音色，只需准备一段 5–10 秒干净无背景音乐的 WAV 人声并写入 `deploy/server/.env`：

```dotenv
# 中英主音色（对话回复朗读）
TTS_REF_WAV=./refs/my_voice.wav
TTS_REF_TEXT=这里填写参考音频对应的准确逐字稿。

# 纯英文单词与例句专属参考音色（强烈推荐给单词卡用户配置，英文发音更地道清晰）
TTS_EN_REF_WAV=./refs/en_voice.wav
TTS_EN_REF_TEXT=Clear pronunciation makes every English word effortless to understand.
```

服务端会自动识别纯英文单词与例句并路由至 `plume-en`，自动补足首尾 40ms 保护缓冲与高采样步数，彻底消除吞音与中文口音串味。

### 5.2 提升专业术语、方言口音与逐字母拼写识别率

- **上下文热词自动联动**：客户端会自动从当前对话近期消息中提取英文术语、代码标识符与专名（如 `React`、`Vue`、`Vite`、`goroutine`、`undermine`），在语音输入时自动传给服务端，大幅提高专有名词与人名命中率。
- **逐字母拼写放心停顿**：如果遇到生僻词或容易听混的缩写，可以直接慢速逐字母拼读（例如「我拼一下，v，u，e，不是 view」或直接念 `u n d e r m i n e`），客户端会自动放宽静音定稿超时至 3.6 秒，服务端自动将字母拼合为标准单词。
- **智能精修**：本地部署强烈建议在 `.env` 中配置 `STT_REFINE_URL`（指向云端强模型或同机大模型），可在 150–350ms 内完成方言同音纠错、拼写重组与中途改口清洗。

### 5.3 常见问题排障

1. **云端 TTS 声音变成 2 倍速尖细声？**
   - 请在插件设置页将 TTS 格式保持为 `auto` 或 `wav`（或确认 `TTSSampleRate` 为 `0` 自动识别）。OpenAI 等云端 `pcm` 默认为 `24000Hz`，新版插件已自动按 `X-Audio-Sample-Rate` 响应头或协议默认值准确匹配，不会误按 48kHz 播放。
2. **连接云端 STT 时报错不支持 WebSocket？**
   - 大多数公有云 STT（OpenAI / 硅基流动 / Groq）仅提供 HTTP 接口；新版插件遇到不支持 WS 的云端接口会自动降级为 HTTP 转写，也可直接在设置页将 STT 模式设为 `HTTP` 减少一次握手。
3. **国内下载 HuggingFace 模型很慢或超时？**
   - 使用 `install.sh` / `install.ps1` 时务必加上 `--cn-mirror`（Windows 为 `-CnMirror`），或在 `.env` 中取消注释 `HF_ENDPOINT=https://hf-mirror.com`。
4. **macOS / Windows 提示无麦克风声音？**
   - 请在系统「隐私与安全性 › 麦克风」中允许 Plume 访问麦克风，并确认系统默认输入设备未静音。
5. **跨设备访问远程 GPU 服务连不上？**
   - 确认远程主机防火墙已放行 `8091` / `8092`（或改用 SSH 隧道 `ssh -L 8091:127.0.0.1:8091 -L 8092:127.0.0.1:8092 <host>`，更安全且免暴露公网端口）。
