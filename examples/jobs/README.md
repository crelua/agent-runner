# 公式ジョブプロファイル

`profiles.json` は配布サンプルの編集元です。各 CLI の工程別定義に実行ファイル、権限、環境、期限、stdin を持たせ、プロファイルに固定のモデル・推論レベル引数を持たせます。

| CLI | 調査時のバージョン | モデル | 推論レベル | 一次実測の範囲 |
| --- | --- | --- | --- | --- |
| Codex CLI | 0.174.0 | `gpt-6.2-sol` | `high` | 起動ヘッダーで `-m` と `-c model_reasoning_effort=high` による値の反映を確認。モデル名は調査環境の既定値を採用 |
| Claude Code | 2.1.345 | `claude-opus-5-5` | `high` | `--model` と `--effort` の受付を確認。初期化イベントで `opus` の解決名と effort の有効化を観測 |
| GitHub Copilot CLI | 1.0.129 | `gpt-6.2-sol` | `medium` | Linux で認証なし起動・ループバックモック 7 工程の境界とオフライン Go/lint・次件分離を観測。macOS 27.2.1 で最小権限 fine-grained PAT（`Copilot Requests: Read-only`）による `gpt-6.2-sol`/`medium` 実推論・`apply_patch`・Seatbelt 書込拒否を確認 |

Codex と Claude の実測は認証なしの起動時挙動まで、Copilot は Linux モック 7 工程と macOS での実認証 1 工程（`integration-test`）までです。いずれも、全工程を通した実認証推論での有効モデル・推論レベル、契約上の利用可否、課金、クォータ到達時の挙動は導入先の隔離環境で確認します。一次実測ログ: [Codex・Claude](https://github.com/crelua/agent-runner/issues/58#issuecomment-7901970588)、[Copilot](https://github.com/crelua/agent-runner/issues/73#issuecomment-7909470250)、[Copilot の配布定義と管理設定の組合せ](https://github.com/crelua/agent-runner/pull/81#issuecomment-7933548928)、[Copilot の macOS 実認証・Seatbelt 確認](https://github.com/crelua/agent-runner/issues/85#issuecomment-7936422575)

既定は計画レビュー・コードレビューで Claude、残りの工程で Codex です。各工程は `<工程>@codex`、`<工程>@claude`、`<工程>@copilot` を明示指定できます。旧ラベル `agent:<cli>-<工程>` の selector は Codex と Claude だけが保持し、Copilot にはありません。共有する投入枠は全定義・全入口を通じて高々1件です。

`codex.json`、`claude.json`、`copilot.json`、`codex-sub.json` は agent 別の生成物です。リポジトリルートで編集元から再生成し、バイト一致を確認します。

```sh
for agent in codex claude copilot codex-sub; do
  go run ./tools/profilegen/cmd/profilegen generate -config examples/jobs/profiles.json -agent "$agent" > "examples/jobs/$agent.json"
  go run ./tools/profilegen/cmd/profilegen check -config examples/jobs/profiles.json -agent "$agent" -file "examples/jobs/$agent.json"
done
```

## Codex の専用 ChatGPT ログインを使う定義

`implementation@codex-sub` と `code-review@codex-sub` は、専用環境で手動起動する macOS の `serve` 用です。[管理設定例](codex-sub-settings/README.md)の導入前提と[結果 v1 の受領契約](result-v1/README.md)を確認してください。

## 出力の伏せ字（`envRedact`）

`profiles.json` では、`envAllow` で API キーやトークンを子プロセスへ渡している定義だけに `envRedact` を指定し、標準出力・標準エラーのログに元の値が残らないようにしています。

- **Claude Code（7 定義）**: `envRedact` に `ANTHROPIC_API_KEY` を指定しています。
- **GitHub Copilot CLI（7 定義）**: `envRedact` に `COPILOT_GITHUB_TOKEN` を指定しています（`--secret-env-vars=COPILOT_GITHUB_TOKEN` はそのまま維持しています）。
- **Codex CLI（既存 7 定義、専用 2 定義）**: `envAllow` で秘密情報を渡していないため、`envRedact` は指定していません。

伏せ字は保険であり、形が変わった値や途中で切れた値はログに残り得るため、ジョブログを外部へ出さない運用は引き続き維持します。

## GitHub Copilot CLI の導入前提

`copilot-*` は、[運用ガイド §12](../../docs/usage.md#12-導入先で確認する事項未検証事項) の Copilot の項目を導入先で確認するまで有効にしません。導入先の契約・課金条件や全 7 工程を通した実認証・OS 隔離は導入環境ごとに確認が必要です。導入しない場合や確認できない場合は、[§4.2](../../docs/usage.md#42-導入先の正本を準備する) に従って正本から取り除きます。手順と照合項目の詳細は [§4.9](../../docs/usage.md#49-github-copilot-cli-の導入前提) にあります。

- **実体**: 版 `1.0.129` のネイティブ実行ファイルを絶対パスで指定します。npm の `copilot` コマンドは Node.js のローダーなので使いません。
- **認証**: `COPILOT_GITHUB_TOKEN` に最小権限の fine-grained PAT を設定し、フォアグラウンド起動だけで使います。配布の LaunchAgent では有効にしません。
- **管理設定**: 予約した具体 type に対応する [`settings.json` テンプレート](copilot-settings/README.md) を、`serve` の停止中に絶対実パスへ展開し、管理者が保護した `COPILOT_HOME/settings.json` に置きます。工程・`env`・方針・保護のどれかが一致しない、または確認できない場合は、配備と投入を保留します。`$` や glob メタ文字を含むパスも配備を保留します。
- **読取範囲**: 全 7 工程が、対象リポジトリの Git 履歴全体と `AR_TRUSTED` を読めます。書込みはできません。投入前に、Git 共通ディレクトリ内の `config` に認証情報がないことを照合します。
- **許可規則の粒度**: `shell(<cmd>:*)` は第 1 サブコマンドまでしか区別しません。固定コマンドへの限定は指示によるもので、実効範囲はサンドボックスと OS の権限で抑えます。
- **初期化**: ジョブごとに `COPILOT_HOME` の履歴・索引（`session-store.db*`）・設定・ロック・ログ、キャッシュ、専用 tmp、CLI のセッション一時領域（Linux では `/tmp/copilot-*`、macOS では `/private/tmp/copilot-*` 相当）を [§8.7](../../docs/usage.md#87-copilot-のジョブで加える手順) の順で初期化します。共有の `TMPDIR` は渡しません。

レビュー工程の既定だけを Copilot に切り替える構成例は [§4.1](../../docs/usage.md#41-正本生成物セレクター) にあります。

agy（Google Antigravity CLI）は配布対象に含めていません。ワークスペースの MCP 定義が無条件に起動し、`--sandbox` で通信や環境変数を遮断できないためです。根拠は [事前調査 #73](https://github.com/crelua/agent-runner/issues/73) と [除外の承認記録](https://github.com/crelua/agent-runner/issues/73#issuecomment-7910794897) にあります。
