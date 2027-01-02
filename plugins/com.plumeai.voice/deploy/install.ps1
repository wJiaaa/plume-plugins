<#
.SYNOPSIS
Plume Voice Windows 本地语音服务一键硬件准入体检与部署脚本（PowerShell）。

.DESCRIPTION
第一步强制运行 deploy\check_hardware.py：
- 无独立 NVIDIA 显卡（纯 CPU / Intel 核显 / AMD 显卡）或显存 < 8 GB 或磁盘可用 < 20 GB 时硬性拒绝（退出码 2），并指引使用云端 API 预设；
- 达标后可选择原生 Windows CUDA 12.4 虚拟环境安装，或通过 -UseDocker 引导 WSL2 + Docker Desktop 一键拉起。

.EXAMPLE
powershell -ExecutionPolicy Bypass -File deploy\install.ps1 -CheckOnly
powershell -ExecutionPolicy Bypass -File deploy\install.ps1 -CnMirror -Start
powershell -ExecutionPolicy Bypass -File deploy\install.ps1 -CnMirror -Mode stt -Start
powershell -ExecutionPolicy Bypass -File deploy\install.ps1 -UseDocker
#>

param(
    [switch]$CheckOnly,
    [switch]$CnMirror,
    [ValidateSet("auto", "all", "stt", "tts")]
    [string]$Mode = "auto",
    [switch]$UseDocker,
    [switch]$Start,
    [switch]$Force
)

$ErrorActionPreference = "Stop"

$ScriptDir = Split-Path -Parent $MyInvocation.MyCommand.Path
$ServerDir = Join-Path $ScriptDir "server"
$VenvDir   = Join-Path $ScriptDir ".venv"
$EnvFile   = Join-Path $ServerDir ".env"
$EnvSample = Join-Path $ServerDir ".env.example"

function Resolve-Python {
    foreach ($cmd in @("python", "py", "python3")) {
        if (Get-Command $cmd -ErrorAction SilentlyContinue) {
            return $cmd
        }
    }
    throw "未找到 Python 3，请先安装 Python 3.10–3.12（勾选 Add python.exe to PATH）后重试。"
}

$Py = Resolve-Python

Write-Host ">>> [1/5] 正在执行 Windows 硬件准入体检..." -ForegroundColor Cyan
& $Py (Join-Path $ScriptDir "check_hardware.py") --disk-path $ScriptDir
$HwExit = $LASTEXITCODE

if ($CheckOnly) {
    exit $HwExit
}

if ($HwExit -ne 0) {
    if ($Force) {
        Write-Warning "你指定了 -Force 跳过硬件准入拦截，可能出现 CUDA OOM、驱动报错或严重卡顿，风险自担！"
    } else {
        Write-Host ""
        Write-Host "[已拦截] 当前 Windows 设备不满足本地部署硬性要求（需独立 NVIDIA GPU >= 8 GB 显存且磁盘 >= 20 GB）。" -ForegroundColor Red
        Write-Host "         请打开 Plume「设置 › 插件 › 语音」，直接选用云端快速预设（OpenAI / 硅基流动 / Groq）即可 1 分钟使用。" -ForegroundColor Yellow
        Write-Host "         （仅高级用户如需强行跳过，请显式传 -Force）"
        exit 2
    }
}

$HwJsonRaw = & $Py (Join-Path $ScriptDir "check_hardware.py") --json --disk-path $ScriptDir
$HwObj = $HwJsonRaw | ConvertFrom-Json
$Tier = $HwObj.tier
$RecMode = if ($HwObj.recommended_profile.mode) { $HwObj.recommended_profile.mode } else { "all" }
$RecSttModel = if ($HwObj.recommended_profile.stt_model) { $HwObj.recommended_profile.stt_model } else { "Qwen/Qwen3-ASR-1.7B" }

if ($Mode -eq "auto") {
    $Mode = $RecMode
}

if (-not (Test-Path $EnvFile)) {
    Copy-Item $EnvSample $EnvFile
    $content = Get-Content $EnvFile -Raw -Encoding UTF8
    $content = $content -replace "(?m)^STT_MODEL=.*$", "STT_MODEL=$RecSttModel"
    if ($CnMirror) {
        $content = $content -replace "(?m)^# HF_ENDPOINT=.*$", "HF_ENDPOINT=https://hf-mirror.com"
    }
    Set-Content -Path $EnvFile -Value $content -Encoding UTF8
    Write-Host ">>> 已生成环境配置文件：$EnvFile" -ForegroundColor Green
}

if ($UseDocker) {
    Write-Host ""
    Write-Host ">>> WSL2 + Docker Desktop 部署模式（硬件档位：$Tier | 模式：$Mode）" -ForegroundColor Cyan
    if (-not (Get-Command docker -ErrorAction SilentlyContinue)) {
        throw "未检测到 docker 命令，请先安装 Docker Desktop 并启用 WSL2 后端与 NVIDIA GPU 支持。"
    }
    $composeFile = Join-Path $ScriptDir "docker-compose.yml"
    $services = @()
    if ($Mode -eq "all" -or $Mode -eq "tts") { $services += "plume-voice-tts" }
    if ($Mode -eq "all" -or $Mode -eq "stt") { $services += "plume-voice-stt" }
    if ($CnMirror) {
        $env:HF_ENDPOINT = "https://hf-mirror.com"
        $env:PIP_INDEX_URL = "https://pypi.tuna.tsinghua.edu.cn/simple"
    }
    Write-Host "执行：docker compose -f `"$composeFile`" up -d --build $($services -join ' ')"
    & docker compose -f $composeFile up -d --build @services
    exit $LASTEXITCODE
}

Write-Host ""
Write-Host ">>> [2/5] 硬件档位：$Tier | 部署模式：$Mode | 推荐 STT 模型：$RecSttModel" -ForegroundColor Cyan
Write-Host ">>> 创建独立 Python 虚拟环境：$VenvDir"
if (-not (Test-Path $VenvDir)) {
    & $Py -m venv $VenvDir
}

$PipExe = Join-Path $VenvDir "Scripts\pip.exe"
$PyVenv = Join-Path $VenvDir "Scripts\python.exe"
$PipArgs = @()
if ($CnMirror) {
    $PipArgs += @("-i", "https://pypi.tuna.tsinghua.edu.cn/simple")
    $env:HF_ENDPOINT = "https://hf-mirror.com"
    Write-Host ">>> 已启用国内镜像加速（PyPI 清华源 + HF_ENDPOINT=https://hf-mirror.com）" -ForegroundColor Green
}

Write-Host ">>> [3/5] 安装 Windows NVIDIA CUDA 12.4 版 PyTorch..."
& $PipExe install --upgrade pip @PipArgs
& $PipExe install torch torchaudio --index-url https://download.pytorch.org/whl/cu124

Write-Host ">>> [4/5] 安装语音服务端依赖..."
& $PipExe install -r (Join-Path $ServerDir "requirements.txt") @PipArgs

Write-Host ">>> [5/5] 安装完成！" -ForegroundColor Green

function Load-DotEnv($Path) {
    if (-not (Test-Path $Path)) { return }
    foreach ($line in (Get-Content $Path -Encoding UTF8)) {
        $trim = $line.Trim()
        if (-not $trim -or $trim.StartsWith("#")) { continue }
        $kv = $trim -split "=", 2
        if ($kv.Count -eq 2) {
            [Environment]::SetEnvironmentVariable($kv[0].Trim(), $kv[1].Trim(), "Process")
        }
    }
}

if ($Start) {
    Load-DotEnv $EnvFile
    if ($Mode -eq "all" -or $Mode -eq "tts") {
        Write-Host ">>> 正在新窗口启动 TTS 服务 (:8091)..."
        Start-Process -FilePath $PyVenv -ArgumentList "`"$(Join-Path $ServerDir 'tts_server.py')`""
    }
    if ($Mode -eq "all" -or $Mode -eq "stt") {
        Write-Host ">>> 正在新窗口启动 STT 服务 (:8092)..."
        Start-Process -FilePath $PyVenv -ArgumentList "`"$(Join-Path $ServerDir 'stt_server.py')`""
    }
}

Write-Host ""
Write-Host "======================================================================" -ForegroundColor Cyan
Write-Host " Plume 插件设置页填写参考（设置 › 插件 › 语音 › 预设选「本地 / 私有 GPU」）："
if ($Mode -eq "all" -or $Mode -eq "tts") { Write-Host "   TTS 服务地址 : http://127.0.0.1:8091   模型: voxcpm2" }
if ($Mode -eq "all" -or $Mode -eq "stt") { Write-Host "   STT 服务地址 : http://127.0.0.1:8092   模式: WebSocket 流式" }
Write-Host "======================================================================" -ForegroundColor Cyan
