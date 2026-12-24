#!/bin/sh
# claude-sub の2定義から runner の直接の子として起動される、管理者保護のラッパー。
# stdout だけを空の固定枠へ向け、exec で Claude Code に置き換わる。取消と期限は CLI に直接届く。
# stderr は runner のジョブログへ残す。対象は macOS で手動起動した serve に限る。
set +x
set -eu
umask 077

# 導入時に置換する。ここと定義の引数・固定指示には同じ絶対実パスを使う。
claude='/ABSOLUTE/PATH/TO/claude'
slot='/ABSOLUTE/PATH/TO/AGENT-RUNNER-SLOT'
sub_home='/ABSOLUTE/PATH/TO/AGENT-RUNNER-CLAUDE-SUB-HOME'

fail() {
    printf 'claude-sub launch: %s\n' "$1" >&2
    exit 1
}

real_dir() {
    [ -d "$1" ] && [ ! -L "$1" ]
}

[ -n "${CLAUDE_CODE_OAUTH_TOKEN:-}" ] || fail 'authentication: CLAUDE_CODE_OAUTH_TOKEN is not set'
real_dir "$sub_home" && real_dir "$sub_home/.claude" || fail 'dedicated HOME is not prepared'
# 保存済みログインを残すと、トークンとは別の認証経路になり得る。
[ ! -e "$sub_home/.claude/.credentials.json" ] && [ ! -L "$sub_home/.claude/.credentials.json" ] ||
    fail 'authentication: saved login exists in dedicated HOME'
real_dir "$slot/cli-tmp" || fail 'CLI temporary directory is not prepared'
real_dir "$slot/output" || fail 'output directory is not prepared'
# トークンを継承する子プロセスを作らないよう、sh の組み込みと展開だけで調べる。
# 読めない枠は展開に失敗しても空と区別できないため、先に実際に開いて確かめる。
[ -x "$slot/output" ] && true < "$slot/output" || fail 'cannot inspect output directory'
for entry in "$slot/output"/* "$slot/output"/.[!.]* "$slot/output"/..?*; do
    [ ! -e "$entry" ] && [ ! -L "$entry" ] || fail 'output directory is not empty'
done
[ -f "$claude" ] && [ -x "$claude" ] || fail 'Claude Code executable is not available'

# envAllow が主な遮断。設定の誤りで渡っても、OAuth より優先される認証と接続先を使わせない。
unset ANTHROPIC_API_KEY ANTHROPIC_AUTH_TOKEN ANTHROPIC_BASE_URL \
    CLAUDE_CODE_USE_BEDROCK CLAUDE_CODE_USE_VERTEX CLAUDE_CODE_USE_FOUNDRY

# CLAUDE_CONFIG_DIR は設定に加え、macOS のキーチェーン項目も普段のログインと分ける。
export HOME="$sub_home"
export CLAUDE_CONFIG_DIR="$sub_home/.claude"
export CLAUDE_CODE_TMPDIR="$slot/cli-tmp"
export CLAUDE_AGENT_SDK_DISABLE_BUILTIN_AGENTS=1
export CLAUDE_CODE_DISABLE_BUNDLED_SKILLS=1

# noclobber により、確認後に現れた出力も上書きせず失敗する。
set -C
exec "$claude" "$@" > "$slot/output/result.json"
