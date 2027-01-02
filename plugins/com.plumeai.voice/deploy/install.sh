#!/usr/bin/env bash
# Plume Voice macOS / Linux 本地语音服务一键体检、安装与启动脚本
# 用法示例：
#   bash deploy/install.sh --check-only            # 仅做硬件准入体检
#   bash deploy/install.sh --cn-mirror --start     # 中国大陆镜像加速，安装并启动 :8091 + :8092
#   bash deploy/install.sh --mode stt --start      # 轻量混合档仅安装启动 STT (:8092)
#   bash deploy/install.sh --rocm --start          # Linux AMD ROCm 实验性安装

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SERVER_DIR="${SCRIPT_DIR}/server"
VENV_DIR="${SCRIPT_DIR}/.venv"
ENV_FILE="${SERVER_DIR}/.env"
RUN_DIR="${SCRIPT_DIR}/.run"

CHECK_ONLY=0
CN_MIRROR=0
USE_ROCM=0
AUTO_START=0
FORCE=0
MODE="auto"   # auto | all | stt | tts
PYTHON_BIN="${PYTHON_BIN:-python3}"

usage() {
  cat <<'EOF'
Plume Voice macOS / Linux 本地语音服务一键部署脚本

选项：
  --check-only     仅执行硬件准入体检并退出
  --cn-mirror      启用国内镜像加速（HF_ENDPOINT=https://hf-mirror.com 与 PyPI 国内源）
  --mode <mode>    部署模式：auto（按硬件档位自动选择）| all | stt | tts
  --rocm           Linux AMD ROCm 实验性模式（安装 ROCm 版 PyTorch）
  --start          安装完成后立即在后台启动所选服务并验证 /health
  --stop           停止通过本脚本启动的后台服务
  --force          [仅限专家] 强制跳过硬件准入拦截（不推荐，低配机极易 OOM/卡死）
  -h, --help       显示本帮助信息
EOF
}

stop_services() {
  if [[ ! -d "${RUN_DIR}" ]]; then
    echo "[Plume Voice] 未发现正在运行的后台服务。"
    return 0
  fi
  for name in tts stt; do
    pid_file="${RUN_DIR}/${name}.pid"
    if [[ -f "${pid_file}" ]]; then
      pid="$(cat "${pid_file}" || true)"
      if [[ -n "${pid}" ]] && kill -0 "${pid}" 2>/dev/null; then
        echo "[Plume Voice] 正在停止 ${name} (PID ${pid})..."
        kill "${pid}" 2>/dev/null || true
      fi
      rm -f "${pid_file}"
    fi
  done
  echo "[Plume Voice] 已停止本地语音后台服务。"
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --check-only) CHECK_ONLY=1; shift ;;
    --cn-mirror) CN_MIRROR=1; shift ;;
    --mode) MODE="${2:-auto}"; shift 2 ;;
    --rocm) USE_ROCM=1; shift ;;
    --start) AUTO_START=1; shift ;;
    --stop) stop_services; exit 0 ;;
    --force) FORCE=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "[错误] 未知参数：$1" >&2; usage; exit 1 ;;
  esac
done

if ! command -v "${PYTHON_BIN}" >/dev/null 2>&1; then
  echo "[错误] 未找到 ${PYTHON_BIN}，请先安装 Python 3.10–3.12。" >&2
  exit 1
fi

echo ">>> [1/5] 正在执行跨平台硬件准入体检..."
set +e
"${PYTHON_BIN}" "${SCRIPT_DIR}/check_hardware.py" --disk-path "${SCRIPT_DIR}"
HW_RC=$?
set -e

if [[ "${CHECK_ONLY}" -eq 1 ]]; then
  exit "${HW_RC}"
fi

if [[ "${HW_RC}" -ne 0 ]]; then
  if [[ "${FORCE}" -eq 1 ]]; then
    echo ""
    echo "[警告] 你指定了 --force 跳过硬件准入拦截，可能出现显存/内存耗尽（OOM）或极慢响应，风险自担！"
  else
    echo ""
    echo "[已拦截] 当前设备不满足本地语音部署最低硬件要求，已中止安装。"
    echo "         请直接按照上方指引在 Plume 插件设置页选择「云端快速预设」即可 1 分钟开箱使用。"
    echo "         （若你是高级用户确需强行继续，请显式附加 --force 参数）"
    exit 2
  fi
fi

# 读取结构化硬件评估结论，自动确定推荐模型与档位
HW_JSON="$("${PYTHON_BIN}" "${SCRIPT_DIR}/check_hardware.py" --json --disk-path "${SCRIPT_DIR}" || true)"
HW_TIER="$("${PYTHON_BIN}" -c 'import json,sys; d=json.loads(sys.argv[1]); print(d.get("tier",""))' "${HW_JSON}" 2>/dev/null || echo "")"
REC_MODE="$("${PYTHON_BIN}" -c 'import json,sys; d=json.loads(sys.argv[1]); print(d.get("recommended_profile",{}).get("mode","all"))' "${HW_JSON}" 2>/dev/null || echo "all")"
REC_STT_MODEL="$("${PYTHON_BIN}" -c 'import json,sys; d=json.loads(sys.argv[1]); print(d.get("recommended_profile",{}).get("stt_model","Qwen/Qwen3-ASR-1.7B"))' "${HW_JSON}" 2>/dev/null || echo "Qwen/Qwen3-ASR-1.7B")"
REC_ROCM="$("${PYTHON_BIN}" -c 'import json,sys; d=json.loads(sys.argv[1]); print("1" if d.get("recommended_profile",{}).get("rocm") else "0")' "${HW_JSON}" 2>/dev/null || echo "0")"

if [[ "${REC_ROCM}" == "1" ]]; then
  USE_ROCM=1
fi

if [[ "${MODE}" == "auto" ]]; then
  MODE="${REC_MODE}"
fi
if [[ "${MODE}" != "all" && "${MODE}" != "stt" && "${MODE}" != "tts" ]]; then
  echo "[错误] --mode 仅支持 auto | all | stt | tts（当前：${MODE}）" >&2
  exit 1
fi

echo ""
echo ">>> [2/5] 硬件档位：${HW_TIER:-custom} | 部署模式：${MODE} | 推荐 STT 模型：${REC_STT_MODEL}"
echo ">>> 创建独立 Python 虚拟环境：${VENV_DIR}"
if [[ ! -d "${VENV_DIR}" ]]; then
  "${PYTHON_BIN}" -m venv "${VENV_DIR}"
fi

PIP_BIN="${VENV_DIR}/bin/pip"
PY_VENV="${VENV_DIR}/bin/python"

PIP_EXTRA_ARGS=()
if [[ "${CN_MIRROR}" -eq 1 ]]; then
  PIP_EXTRA_ARGS=(-i "https://pypi.tuna.tsinghua.edu.cn/simple")
  export HF_ENDPOINT="https://hf-mirror.com"
  echo ">>> 已启用国内镜像加速（PyPI 清华源 + HF_ENDPOINT=https://hf-mirror.com）"
fi

echo ">>> [3/5] 安装对应平台 PyTorch 与服务端依赖..."
"${PIP_BIN}" install --upgrade pip "${PIP_EXTRA_ARGS[@]}"

OS_NAME="$(uname -s | tr '[:upper:]' '[:lower:]')"
if [[ "${OS_NAME}" == "darwin" ]]; then
  "${PIP_BIN}" install torch torchaudio "${PIP_EXTRA_ARGS[@]}"
elif [[ "${USE_ROCM}" -eq 1 ]]; then
  echo ">>> 安装 Linux AMD ROCm 版 PyTorch（实验性）..."
  "${PIP_BIN}" install torch torchaudio --index-url https://download.pytorch.org/whl/rocm6.2
else
  echo ">>> 安装 Linux NVIDIA CUDA 12.4 版 PyTorch..."
  "${PIP_BIN}" install torch torchaudio --index-url https://download.pytorch.org/whl/cu124
fi

"${PIP_BIN}" install -r "${SERVER_DIR}/requirements.txt" "${PIP_EXTRA_ARGS[@]}"

echo ">>> [4/5] 初始化环境配置文件：${ENV_FILE}"
if [[ ! -f "${ENV_FILE}" ]]; then
  cp "${SERVER_DIR}/.env.example" "${ENV_FILE}"
  # 写入本次体检推荐模型与国内镜像设置
  "${PY_VENV}" - "${ENV_FILE}" "${REC_STT_MODEL}" "${CN_MIRROR}" <<'PY'
import sys
env_path, stt_model, cn = sys.argv[1], sys.argv[2], sys.argv[3]
lines = open(env_path, "r", encoding="utf-8").read().splitlines()
out = []
for ln in lines:
    if ln.startswith("STT_MODEL="):
        out.append(f"STT_MODEL={stt_model}")
    elif cn == "1" and ln.startswith("# HF_ENDPOINT="):
        out.append("HF_ENDPOINT=https://hf-mirror.com")
    else:
        out.append(ln)
open(env_path, "w", encoding="utf-8").write("\n".join(out) + "\n")
PY
  echo "    已生成 ${ENV_FILE}（你可随时编辑配置云端/本地精修 LLM 与自定义音色参考音频）。"
else
  echo "    保留已有 ${ENV_FILE}，未覆盖你的个人配置。"
fi

start_one() {
  local svc="$1"
  local script="$2"
  local port="$3"
  mkdir -p "${RUN_DIR}"
  local log_file="${RUN_DIR}/${svc}.log"
  local pid_file="${RUN_DIR}/${svc}.pid"

  if [[ -f "${pid_file}" ]]; then
    old_pid="$(cat "${pid_file}" || true)"
    if [[ -n "${old_pid}" ]] && kill -0 "${old_pid}" 2>/dev/null; then
      kill "${old_pid}" 2>/dev/null || true
      sleep 1
    fi
  fi

  echo ">>> 启动 ${svc} 服务（端口 :${port}，首次启动将自动下载模型权重，日志：${log_file}）..."
  (
    set -a
    # shellcheck disable=SC1090
    source "${ENV_FILE}"
    set +a
    nohup "${PY_VENV}" "${SERVER_DIR}/${script}" >"${log_file}" 2>&1 &
    echo $! >"${pid_file}"
  )
}

echo ">>> [5/5] 部署完成！"
if [[ "${AUTO_START}" -eq 1 ]]; then
  if [[ "${MODE}" == "all" || "${MODE}" == "tts" ]]; then
    start_one "tts" "tts_server.py" "${TTS_PORT:-8091}"
  fi
  if [[ "${MODE}" == "all" || "${MODE}" == "stt" ]]; then
    start_one "stt" "stt_server.py" "${STT_PORT:-8092}"
  fi
  echo ""
  echo "服务已在后台拉起（首次需下载数 GB 模型权重，可用 tail -f ${RUN_DIR}/*.log 查看进度）。"
  echo "就绪后可用以下命令验证健康检查："
  [[ "${MODE}" == "all" || "${MODE}" == "tts" ]] && echo "  curl -s http://127.0.0.1:8091/health"
  [[ "${MODE}" == "all" || "${MODE}" == "stt" ]] && echo "  curl -s http://127.0.0.1:8092/health"
  echo "停止服务：bash deploy/install.sh --stop"
else
  echo ""
  echo "手动启动命令（建议开启两个终端分别观察首次模型下载进度）："
  [[ "${MODE}" == "all" || "${MODE}" == "tts" ]] && echo "  set -a && source deploy/server/.env && set +a && deploy/.venv/bin/python deploy/server/tts_server.py"
  [[ "${MODE}" == "all" || "${MODE}" == "stt" ]] && echo "  set -a && source deploy/server/.env && set +a && deploy/.venv/bin/python deploy/server/stt_server.py"
fi

echo ""
echo "======================================================================"
echo " Plume 插件设置页填写参考（设置 › 插件 › 语音 › 预设选「本地 / 私有 GPU」）："
[[ "${MODE}" == "all" || "${MODE}" == "tts" ]] && echo "   TTS 服务地址 : http://127.0.0.1:8091   模型: voxcpm2"
[[ "${MODE}" == "all" || "${MODE}" == "stt" ]] && echo "   STT 服务地址 : http://127.0.0.1:8092   模式: WebSocket 流式"
echo "======================================================================"
