#!/bin/sh
set -eu
umask 077

operation=$1
shift
backup_dir=backup
mkdir -p "$backup_dir"
chmod 700 "$backup_dir"
# 防止多个备份或恢复同时操作同一个 Compose 项目。
exec 9> "$backup_dir/.maintenance.lock"
flock -n 9 || { echo '另一项数据库维护正在运行' >&2; exit 1; }
work=$(mktemp -d "$backup_dir/.maintenance.XXXXXXXX")
trap 'rm -rf "$work"' EXIT
trap 'exit 1' HUP INT TERM
stamp=$(date -u +%Y%m%dT%H%M%SZ)
unique=${work##*.}

publish() {
    [ -s "$work/snapshot.db" ] || { echo '未收到数据库快照' >&2; return 1; }
    ln "$work/snapshot.db" "$1"
    printf '已保存快照：%s\n' "$1"
}

case $operation in
    backup)
        "$@" exec -T todoapp sh /app/sqlite-maintenance.sh backup > "$work/snapshot.db"
        publish "$backup_dir/todoapp_${stamp}_${unique}.db"
        ;;
    restore)
        [ "${CONFIRM_RESTORE:-}" = YES ] || { echo '恢复会覆盖当前数据库；请设置 CONFIRM_RESTORE=YES' >&2; exit 2; }
        [ -n "${BACKUP_FILE:-}" ] && [ -f "$BACKUP_FILE" ] || { echo '请通过 BACKUP_FILE 指定备份文件' >&2; exit 2; }
        cp -- "$BACKUP_FILE" "$work/restore.db"
        "$@" run --rm --no-deps -T todoapp sh /app/sqlite-maintenance.sh check < "$work/restore.db"
        "$@" stop todoapp
        echo '应用已停止；后续失败时不会自动恢复业务流量。' >&2
        "$@" run --rm --no-deps -T todoapp sh /app/sqlite-maintenance.sh backup > "$work/snapshot.db"
        publish "$backup_dir/pre_restore_${stamp}_${unique}.db"
        "$@" run --rm --no-deps -T todoapp sh /app/sqlite-maintenance.sh restore < "$work/restore.db"
        echo '数据库已恢复。应用保持停止；完成密钥、会话和客户端游标检查后再启动。'
        ;;
    *) exit 2 ;;
esac
