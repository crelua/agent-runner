#!/bin/sh
set +x
unset AGENT_RUNNER_TOKEN token

# 導入時に置換する。上位ディレクトリと実行ファイルは信頼済みの絶対パスに置く。
token_file='/ABSOLUTE/PATH/agent-runner/private/token'
runner='/ABSOLUTE/PATH/agent-runner/bin/agent-runner'

fail() {
    printf 'agent-runner launch: %s\n' "$1" >&2
    exit 1
}

os=$(/usr/bin/uname -s) || fail 'cannot identify OS'
uid=$(/usr/bin/id -u) || fail 'cannot identify service UID'
token_dir=${token_file%/*}

# BSD/GNU で同じ「UID,8進モード,リンク数,バイト数」を得る。
metadata() {
    case "$os" in
        Darwin) /usr/bin/stat -f '%u,%OLp,%l,%z' "$1" ;;
        Linux) /usr/bin/stat -c '%u,%a,%h,%s' "$1" ;;
        *) return 1 ;;
    esac
}

[ -f "$token_file" ] && [ ! -L "$token_file" ] || fail 'token must be a regular file'
file_info=$(metadata "$token_file" 2>/dev/null) || fail 'cannot inspect token file'
[ "${file_info%%,*}" = "$uid" ] || fail 'token owner must match service UID'
case "${file_info#*,}" in
    600,1,64) expected_line_end=eof ;;
    600,1,65) expected_line_end=lf ;;
    *) fail 'token file must have mode 0600, one link and 64 or 65 bytes' ;;
esac

[ -d "$token_dir" ] && [ ! -L "$token_dir" ] || fail 'token directory must be a real directory'
dir_info=$(metadata "$token_dir" 2>/dev/null) || fail 'cannot inspect token directory'
case "$dir_info" in
    "$uid",[0-7][0145][0145],* | "$uid",[0-7][0-7][0145][0145],*) ;;
    *) fail 'token directory must be writable only by its owner' ;;
esac

if [ "$os" = Darwin ]; then
    # macOS の ACL はモードビットとは別にアクセス権を与えられる。
    newline='
'
    for path in "$token_dir" "$token_file"; do
        listing=$(LC_ALL=C /bin/ls -blde "$path" 2>/dev/null) || fail 'cannot inspect token ACL'
        case "$listing" in
            *"$newline"*) fail 'token path must have no ACL' ;;
        esac
    done
fi

# read の結果とファイルのバイト数を突き合わせ、末尾LFは最大1個だけ許可する。
if IFS= read -r token 2>/dev/null < "$token_file"; then
    line_end=lf
else
    line_end=eof
fi
[ "$line_end" = "$expected_line_end" ] && [ "${#token}" -eq 64 ] || fail 'invalid token format'
case "$token" in
    *[!0123456789abcdefABCDEF]*) fail 'invalid token format' ;;
esac

export AGENT_RUNNER_TOKEN="$token"
exec "$runner" serve
