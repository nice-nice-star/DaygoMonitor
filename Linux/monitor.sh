#!/usr/bin/env bash
set -euo pipefail

# Resolve paths relative to this script, independent of the caller's directory.
script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
cd -- "$script_dir"

if (( $# > 1 )); then
    echo "用法：$0 [Daygo进程PID]" >&2
    exit 2
fi
if [[ ! -x ./monitor ]]; then
    echo "找不到可执行的 monitor，请先在 Linux 目录运行：go build -o monitor ./cmd/monitor" >&2
    exit 1
fi

pid="${1:-}"
if [[ -z "$pid" ]]; then
    if ! command -v pgrep >/dev/null 2>&1; then
        echo "找不到 pgrep，请安装 procps 或手动传入 PID：$0 <PID>" >&2
        exit 1
    fi
    if matches="$(pgrep -a -i daygo)"; then
        printf '找到以下 Daygo 进程：\n%s\n' "$matches"
    else
        status=$?
        if (( status == 1 )); then
            echo "未找到 Daygo 进程，请先启动 Daygo。" >&2
        else
            echo "pgrep 查找失败，退出码：$status" >&2
        fi
        exit 1
    fi
    mapfile -t candidates <<< "$matches"
    if (( ${#candidates[@]} == 1 )); then
        pid="${candidates[0]%% *}"
    else
        if [[ ! -t 0 ]]; then
            echo "存在多个匹配进程，请明确指定：$0 <PID>" >&2
            exit 1
        fi
        read -r -p "请输入要监测的 Daygo 主进程 PID：" pid
        found=false
        for candidate in "${candidates[@]}"; do
            if [[ "${candidate%% *}" == "$pid" ]]; then
                found=true
                break
            fi
        done
        if [[ "$found" != true ]]; then
            echo "所选 PID 不在匹配列表中。" >&2
            exit 1
        fi
    fi
fi

if [[ ! "$pid" =~ ^[1-9][0-9]*$ ]]; then
    echo "PID 必须是正整数。" >&2
    exit 2
fi

# Nanoseconds reduce collisions between runs started within the same second.
out="runs/$(date +%Y%m%d-%H%M%S-%N)"
printf '开始监测 PID %s，时长 10 分钟；Ctrl+C 可提前结束。\n输出目录：%s/%s\n' "$pid" "$script_dir" "$out"
exec ./monitor collect -pid "$pid" -duration 10m -out "$out"
