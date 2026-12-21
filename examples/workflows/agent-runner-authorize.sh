#!/bin/sh
# agent-runner-submit.yml から呼ばれる認可・送信スクリプト（コピー用テンプレート）。
#
# 導入時は workflow と同じ版のこのファイルを、専用 self-hosted runner 上の管理者だけが書込める
# 絶対パス（workflow の run 行に記載したパス）へ設置する。イベント値はすべて環境変数のデータとして受け取り、
# コードとして評価しない。依存は POSIX sh の組込みコマンドと、配布済みの agent-runner submit だけである。
# 許可される selector と具体 type の対応は、保護済みホスト上の /opt/agent-runner/etc/routes.tsv
# （または管理者設定の絶対パス）だけをデータとして読む。
#
#   authorize: トークンを持たない認可ステップ。許可時だけ検証済みの selector・job_type・issue_number を
#              GITHUB_OUTPUT へ書き、拒否時は固定の分類だけを標準エラーへ出して非ゼロ終了する。
#   submit:    認可後の送信ステップ。入力と routes.tsv の対応を再照合し、解決前の入力 selector で固定した
#              run 単位の冪等キーで submit を 1 回 exec する。
#              submit の終了コード（受付成功 0・409 等の失敗 1・設定不備 2）をそのまま返す。
set -eu
set -f
umask 077
# 区切りは空白・タブ・改行に固定する（コマンド置換の末尾改行除去を避けるため番兵を付けて外す）。
IFS=$(printf ' \t\n.')
IFS=${IFS%.}
LC_ALL=C
export LC_ALL

readonly DEFAULT_ROUTES_FILE='/opt/agent-runner/etc/routes.tsv'
# workflow_dispatch・issues とも既定ブランチ main 上の workflow だけを認める。
readonly TRUSTED_REF='refs/heads/main'
readonly LABEL_PREFIX='agent:'
readonly TAB=$(printf '\t')
readonly NL='
'

# deny は入力値を再掲せず、固定の分類だけを出して終了する。
deny() {
	printf 'unauthorized: %s\n' "$1" >&2
	exit 1
}

# fail は設定・呼出しの不備を固定文言で報告する。
fail() {
	printf '%s\n' "$1" >&2
	exit 2
}

# is_decimal_id は先頭ゼロなしの正の十進整数（ASCII 数字のみ）かを判定する。
is_decimal_id() {
	case $1 in
	'' | 0* | *[!0-9]*) return 1 ;;
	esac
	return 0
}

# is_identifier は小文字 ASCII 英数字と内部ハイフンだけの識別子かを判定する。
is_identifier() {
	case $1 in
	'' | -* | *- | *[!a-z0-9-]*) return 1 ;;
	esac
	return 0
}

# is_selector は <identifier> または <identifier>@<identifier> 形式かを判定する。
is_selector() {
	case $1 in
	*@*)
		sel_stage=${1%%@*}
		sel_profile=${1#*@}
		case $sel_profile in
		*@*) return 1 ;;
		esac
		is_identifier "$sel_stage" && is_identifier "$sel_profile"
		;;
	*)
		is_identifier "$1"
		;;
	esac
}

# resolve_route は routes.tsv 全体を厳密検査したうえで、第1引数の selector に対応する具体 type を
# RESOLVED_TYPE へ設定する。
# 戻り値: 0=一致 / 1=未知名 / 2=表欠損・形式異常・重複 / 3=環境設定不備
resolve_route() {
	target_selector=$1
	RESOLVED_TYPE=''

	if [ "${AGENT_RUNNER_ROUTES_FILE+set}" = 'set' ]; then
		routes_file=$AGENT_RUNNER_ROUTES_FILE
	else
		routes_file=$DEFAULT_ROUTES_FILE
	fi
	case $routes_file in
	/*) ;;
	*) return 3 ;;
	esac
	if [ ! -f "$routes_file" ] || [ ! -r "$routes_file" ]; then
		return 2
	fi

	seen_selectors=$NL
	row_count=0
	matched_type=''

	# 全行を検査し、一致が見つかった後でも後続行の形式異常・重複を見逃さない。
	while IFS='' read -r line || [ -n "$line" ]; do
		case $line in
		'' | *[!a-z0-9@"$TAB"-]*)
			# 空白・CR・大文字・空行を含め、許可文字以外はすべて形式異常とする。
			return 2
			;;
		*"$TAB"*)
			row_selector=${line%%"$TAB"*}
			row_type=${line#*"$TAB"}
			;;
		*)
			return 2
			;;
		esac
		case $row_type in
		*"$TAB"*) return 2 ;;
		esac
		if ! is_selector "$row_selector" || ! is_identifier "$row_type"; then
			return 2
		fi
		case $seen_selectors in
		*"$NL$row_selector$NL"*) return 2 ;;
		esac
		seen_selectors="$seen_selectors$row_selector$NL"
		row_count=$((row_count + 1))

		if [ "$row_selector" = "$target_selector" ]; then
			matched_type=$row_type
		fi
	done <"$routes_file"

	if [ "$row_count" -eq 0 ]; then
		return 2
	fi
	if [ -z "$matched_type" ]; then
		return 1
	fi
	RESOLVED_TYPE=$matched_type
	return 0
}

# sender_allowed は許可表（空白区切りの正十進 ID）の要素に完全一致するかを判定する。
# 許可表が未設定・空、または1要素でも不正な場合は表全体を壊れたものとして全員を拒否する。
sender_allowed() {
	allowed=1
	count=0
	for id in ${AGENT_RUNNER_ALLOWED_SENDER_IDS-}; do
		if ! is_decimal_id "$id"; then
			deny allowlist
		fi
		count=$((count + 1))
		if [ "$id" = "$1" ]; then
			allowed=0
		fi
	done
	if [ "$count" -eq 0 ]; then
		deny allowlist
	fi
	return "$allowed"
}

# check_common はイベント種別によらない ref・主体・再実行者の条件を確認する。
check_common() {
	if [ "${AR_REF-}" != "$TRUSTED_REF" ]; then
		deny ref
	fi
	if [ "${AR_SENDER_TYPE-}" != 'User' ]; then
		deny sender
	fi
	if ! is_decimal_id "${AR_SENDER_ID-}" || [ "$AR_SENDER_ID" != "${AR_ACTOR_ID-}" ]; then
		deny sender
	fi
	# Re-run は元の起動者本人に限る（triggering_actor は再実行した主体）。
	if [ -z "${AR_ACTOR-}" ] || [ "${AR_TRIGGERING_ACTOR-}" != "$AR_ACTOR" ]; then
		deny actor
	fi
}

authorize() {
	case ${GITHUB_OUTPUT-} in
	/*) ;;
	*) fail invalid_environment ;;
	esac

	check_common
	case ${AR_EVENT_NAME-} in
	workflow_dispatch)
		selector=${AR_INPUT_JOB_TYPE-}
		issue_number=${AR_INPUT_ISSUE_NUMBER-}
		;;
	issues)
		if [ "${AR_EVENT_ACTION-}" != 'labeled' ]; then
			deny action
		fi
		if ! sender_allowed "$AR_SENDER_ID"; then
			deny sender
		fi
		label=${AR_LABEL_NAME-}
		case $label in
		"$LABEL_PREFIX"*) selector=${label#"$LABEL_PREFIX"} ;;
		*) deny label ;;
		esac
		issue_number=${AR_EVENT_ISSUE_NUMBER-}
		;;
	*)
		deny event
		;;
	esac

	if ! is_selector "$selector"; then
		deny job_type
	fi
	resolve_rc=0
	resolve_route "$selector" || resolve_rc=$?
	case $resolve_rc in
	0) ;;
	1) deny job_type ;;
	2) deny routes ;;
	*) fail invalid_environment ;;
	esac
	if ! is_decimal_id "$issue_number"; then
		deny issue_number
	fi
	# 検証済みの selector・具体 type・issue 番号だけを 1 回の書込みで出力する。
	printf 'selector=%s\njob_type=%s\nissue_number=%s\n' "$selector" "$RESOLVED_TYPE" "$issue_number" >>"$GITHUB_OUTPUT"
}

submit() {
	bin=${AGENT_RUNNER_BIN-}
	case $bin in
	/*) ;;
	*) fail invalid_environment ;;
	esac

	selector=${AR_SELECTOR-}
	job_type=${AR_JOB_TYPE-}
	issue_number=${AR_ISSUE_NUMBER-}
	event_name=${AR_EVENT_NAME-}
	case $event_name in
	workflow_dispatch | issues) ;;
	*) fail invalid_submission ;;
	esac
	if ! is_selector "$selector" || ! is_identifier "$job_type" || ! is_decimal_id "$issue_number" ||
		! is_decimal_id "${AR_REPOSITORY_ID-}" || ! is_decimal_id "${AR_RUN_ID-}"; then
		fail invalid_submission
	fi

	resolve_rc=0
	resolve_route "$selector" || resolve_rc=$?
	case $resolve_rc in
	0) ;;
	3) fail invalid_environment ;;
	*) fail invalid_submission ;;
	esac
	if [ "$RESOLVED_TYPE" != "$job_type" ]; then
		fail invalid_submission
	fi

	# 冪等キーは解決前の入力 selector で固定し、旧名投入時は旧キーと互換にする。
	# run_attempt・時刻・可変な本文は含めない。同じ run の再実行は同じキーになり、解決先変更時は 409 で止まる。
	key="gh:$AR_REPOSITORY_ID:$event_name:$AR_RUN_ID:$selector"
	exec "$bin" submit --type "$job_type" --idempotency-key "$key" \
		--work-dir "issue-$issue_number" --param "issue_number=$issue_number"
}

if [ "$#" -ne 1 ]; then
	fail usage
fi
case $1 in
authorize) authorize ;;
submit) submit ;;
*) fail usage ;;
esac
