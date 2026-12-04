#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")"
if [[ ! -x ./monitor ]]; then echo '请先构建：go build -o monitor ./cmd/monitor' >&2; exit 1; fi
scene="${1:-}"
if [[ -z "$scene" ]]; then
 echo '先手动配置 Daygo；此脚本不会开启/关闭录制或 AI。'
 select scene in baseline idle recording analysis playback; do [[ -n "$scene" ]] && break; done
fi
case "$scene" in
 baseline) echo '场景：Daygo 未启动。';;
 idle) echo '场景：Daygo 已启动，录制关闭。';;
 recording) echo '场景：录制开启，AI 分析关闭。';;
 analysis) echo '场景：录制和 AI 分析开启。';;
 playback) echo '场景：保持固定设置，执行回放。';;
 *) echo '用法：./experiment.sh [baseline|idle|recording|analysis|playback] [PID]' >&2; exit 2;;
esac
settings="${MONITOR_SETTINGS:-}"
if [[ -z "$settings" ]]; then read -r -p '输入同组实验的配置标记（如 1080p-10s-v1，勿含私人信息）：' settings; fi
args=(experiment -scene "$scene" -settings "$settings" -duration "${MONITOR_DURATION:-10m}")
if [[ "$scene" != baseline ]]; then
 pid="${2:-}"
 if [[ -z "$pid" ]]; then
  matches="$(pgrep -i daygo || true)"
  mapfile -t candidates <<< "$matches"
  if [[ -n "$matches" && ${#candidates[@]} == 1 ]]; then pid="${candidates[0]}";
  else printf '候选 PID：\n%s\n' "$matches"; read -r -p '输入 Daygo 主进程 PID：' pid; fi
 fi
 [[ "$pid" =~ ^[1-9][0-9]*$ ]] || { echo 'PID 必须是正整数' >&2; exit 2; }
 args+=(-pid "$pid")
fi
if [[ -n "${MONITOR_SHARED_PID:-}" ]]; then args+=(-watch-pid "$MONITOR_SHARED_PID"); fi
read -r -p '确认已设置好上述场景，按 Enter 开始（Ctrl+C 取消）：' _
exec ./monitor "${args[@]}"
