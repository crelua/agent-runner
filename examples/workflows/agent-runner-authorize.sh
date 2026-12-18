#!/bin/sh
# agent-runner-submit.yml から呼ばれる認可・送信スクリプト（コピー用テンプレート）。
#
# 導入時は workflow と同じ版のこのファイルを、専用 self-hosted runner 上の管理者だけが書込める
# 絶対パス（workflow の run 行に記載したパス）へ設置する。イベント値はすべて環境変数のデータとして受け取り、
# コードとして評価しない。依存は POSIX sh の組込みコマンドと、配布済みの agent-runner submit だけである。
#
#   authorize: トークンを持たない認可ステップ。許可時だけ検証済みの job_type と issue_number を
#              GITHUB_OUTPUT へ書き、拒否時は固定の分類だけを標準エラーへ出して非ゼロ終了する。
#   submit:    認可後の送信ステップ。入力を再検証し、run 単位の冪等キーで submit を1回 exec する。
#              submit の終了コード（受付成功 0・409 等の失敗 1・設定不備 2）をそのまま返す。
set -eu
set -f
umask 077
# 区切りは空白・タブ・改行に固定する（コマンド置換の末尾改行除去を避けるため番兵を付けて外す）。
IFS=$(printf ' \t\n.')
IFS=${IFS%.}
LC_ALL=C
export LC_ALL

# 許可する工程（D04）。種別は <claude|codex>-<stage> の 14 通りに限る。
readonly STAGES='pre-investigation implementation-planning plan-review implementation code-review integration-test security-audit'
readonly CLIS='claude codex'
# workflow_dispatch・issues とも既定ブランチ main 上の workflow だけを認める。
readonly TRUSTED_REF='refs/heads/main'
readonly LABEL_PREFIX='agent:'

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

# is_job_type は 14 通りの固定種別のいずれかに大小文字を区別して完全一致するかを判定する。
is_job_type() {
	for cli in $CLIS; do
		for stage in $STAGES; do
			if [ "$1" = "$cli-$stage" ]; then
				return 0
			fi
		done
	done
	return 1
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
		job_type=${AR_INPUT_JOB_TYPE-}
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
		"$LABEL_PREFIX"*) job_type=${label#"$LABEL_PREFIX"} ;;
		*) deny label ;;
		esac
		issue_number=${AR_EVENT_ISSUE_NUMBER-}
		;;
	*)
		deny event
		;;
	esac

	if ! is_job_type "$job_type"; then
		deny job_type
	fi
	if ! is_decimal_id "$issue_number"; then
		deny issue_number
	fi
	# 検証済みの識別子だけを1回の書込みで出力する。
	printf 'job_type=%s\nissue_number=%s\n' "$job_type" "$issue_number" >>"$GITHUB_OUTPUT"
}

submit() {
	bin=${AGENT_RUNNER_BIN-}
	case $bin in
	/*) ;;
	*) fail invalid_environment ;;
	esac

	job_type=${AR_JOB_TYPE-}
	issue_number=${AR_ISSUE_NUMBER-}
	event_name=${AR_EVENT_NAME-}
	case $event_name in
	workflow_dispatch | issues) ;;
	*) fail invalid_submission ;;
	esac
	if ! is_job_type "$job_type" || ! is_decimal_id "$issue_number" ||
		! is_decimal_id "${AR_REPOSITORY_ID-}" || ! is_decimal_id "${AR_RUN_ID-}"; then
		fail invalid_submission
	fi

	# run_attempt・時刻・可変な本文は含めない。同じ run の再実行は同じ内容・同じキーになる。
	key="gh:$AR_REPOSITORY_ID:$event_name:$AR_RUN_ID:$job_type"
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
