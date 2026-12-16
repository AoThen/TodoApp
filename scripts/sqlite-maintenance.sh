#!/bin/sh
set -eu
umask 077

operation=$1
db=${DATABASE_URL:-/app/data/todoapp.db}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
trap 'exit 1' HUP INT TERM
snapshot=$work/snapshot.db

validate() {
    [ -s "$1" ] || { echo '快照为空' >&2; return 1; }
    result=$(sqlite3 -batch -bail -readonly "$1" 'PRAGMA integrity_check;') || return 1
    [ "$result" = ok ] || { printf '%s\n' "$result" >&2; return 1; }
    # 完整的 SQLite 文件也不一定是 TodoApp 数据库。
    sqlite3 -batch -bail -readonly "$1" 'SELECT id FROM users LIMIT 0; SELECT id, user_id FROM tasks LIMIT 0; SELECT user_id FROM sync_meta LIMIT 0;'
}

case $operation in
    backup)
        sqlite3 -batch -bail -readonly "$db" '.timeout 5000' ".backup '$snapshot'"
        validate "$snapshot"
        cat "$snapshot"
        ;;
    check)
        cat > "$snapshot"
        validate "$snapshot"
        ;;
    restore)
        cat > "$snapshot"
        validate "$snapshot"
        [ -s "$db" ] || { echo '目标数据库不存在，拒绝覆盖' >&2; exit 1; }
        sqlite3 -batch -bail "$db" '.timeout 5000' ".restore '$snapshot'"
        validate "$db"
        ;;
    *) exit 2 ;;
esac
