#!/usr/bin/env bash
# 清理 fuzz 长跑在 /tmp 遗留的临时目录。
#
#   bash scripts/clean_tmp.sh                 # 只试算，不删
#   bash scripts/clean_tmp.sh --run           # 真的删
#   bash scripts/clean_tmp.sh --run --min-age-min 30
#
# 背景：fuzz 会反复 SIGKILL 被测测试进程，Go 的 TMPDIR（go-build*、Test*、
# etcd-integration*、raftexample*）来不及回收就在 /tmp 里堆积。2026-10-03 跑
# etcdG 的 tests/* 时一小时漏了 40G，/tmp 累计 47G，继续下去会撑满磁盘并杀掉长跑。
#
# 名单外的残留：`T.TempDir()` 用的是「测试函数名 + 随机数字」（如
# AllowsRPCEmptyDenyMatchInAllow100379806、update_with_symlink2_782218582），
# 上面四条模式一条都不命中。2026-11-15 grpcF 复跑里 18512 个已超过 60 分钟的此类
# 目录一直在报 nothing to reclaim，所以补一条按属主和命名形态收口的通用规则。
#
# 安全边界：只碰 /tmp 顶层、只碰下面列出的模式、且只碰 mtime 老于 --min-age-min 的条目
# （正在写入的临时目录 mtime 必然是新的，因此不会被删）。--min-age-min 默认 60，必须
# 大于当前统一的会话上限（1800s，grpcF 定向实验为 2400s，均小于 60 分钟），否则可能
# 删掉正在使用的目录、影响实验结果。路径不是 /tmp 直接拒绝执行。

set -uo pipefail

tmp_root=/tmp
min_age_min=60
do_run=false

while (($# > 0)); do
    case "$1" in
        --run) do_run=true; shift ;;
        --tmp-root) tmp_root=${2:?missing value for --tmp-root}; shift 2 ;;
        --min-age-min) min_age_min=${2:?missing value for --min-age-min}; shift 2 ;;
        *) echo "ERROR: unknown argument: $1" >&2; exit 2 ;;
    esac
done

[[ "$tmp_root" == /tmp ]] || { echo "REFUSE: tmp_root must be /tmp, got $tmp_root" >&2; exit 2; }
[[ "$min_age_min" =~ ^[0-9]+$ ]] || { echo "REFUSE: --min-age-min must be a number" >&2; exit 2; }

tmp_owner=$(id -un)

# 候选清单只算一次，试算和删除共用，避免两处匹配条件走偏。
mapfile -d '' victims < <(
    {
        find "$tmp_root" -maxdepth 1 -mindepth 1 -type d \
            \( -name 'go-build*' -o -name 'Test*' -o -name 'etcd-integration*' -o -name 'raftexample*' \) \
            -user "$tmp_owner" -mmin +"$min_age_min" -print0 2>/dev/null
        find "$tmp_root" -maxdepth 1 -mindepth 1 -type d \
            ! -name '.*' ! -name 'systemd-private-*' ! -name 'snap-private-tmp' \
            -user "$tmp_owner" -mmin +"$min_age_min" \
            -regex '.*/[^/.]*[0-9]+' -print0 2>/dev/null
    } | sort -zu
)

if ((${#victims[@]} == 0)); then
    echo "CLEAN_TMP nothing to reclaim (min_age_min=$min_age_min)"
    exit 0
fi

used_before=$(df --output=used -k "$tmp_root" | tail -1 | tr -dc '0-9')
echo "CLEAN_TMP candidates=${#victims[@]} user=$tmp_owner min_age_min=$min_age_min df_used_kb=$used_before"

if ! $do_run; then
    echo "CLEAN_TMP DRY (add --run to delete)"
    printf '  %s\n' "${victims[@]}" | head -20
    exit 0
fi

printf '%s\0' "${victims[@]}" | xargs -0 rm -rf --
rc=$?
used_after=$(df --output=used -k "$tmp_root" | tail -1 | tr -dc '0-9')
echo "CLEAN_TMP DONE rc=$rc reclaimed_kb=$(( used_before - used_after ))"
echo "CLEAN_TMP entries_left=$(find "$tmp_root" -maxdepth 1 -mindepth 1 2>/dev/null | wc -l) total=$(du -shx "$tmp_root" 2>/dev/null | tail -1)"
