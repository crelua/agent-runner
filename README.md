# agent-runner

指定された非対話の工程（AI CLI・生成ジョブ・コマンド）を、重複なく・安全に・確実に実行管理するローカル実行ランナー（Go 製単一バイナリ）。

## 主な特徴

- **ローカル閉域と認証**: `127.0.0.1` に限定して待ち受け、`Host` / `Origin` 検証と Bearer トークン認証を必須とします。
- **永続キューと直列実行**: SQLite によるジョブ永続化、冪等キー（`idempotencyKey`）による重複投入防止、直列ワーカー（同時実行数 1）での状態管理を行います。
- **許可リスト型の安全な起動**: 設定ファイルに登録された固定実行ファイル・引数配列・`stdin` テンプレートのみを実行します。シェル展開（`sh -c` 等）は行わず、作業ディレクトリの境界検証、環境変数の Allowlist（`envAllow`）、ログの伏せ字（`envRedact`）を備えています。
- **OS・親プロセスへの委任**: 自身でデーモン化やログローテーションは行わず、`agent-runner serve` としてフォアグラウンドで動作します。常駐化は `launchd` / `systemd` 等に委任します。

## 責務と対象エージェント

`agent-runner` は、**非対話（headless）モードで安全に隔離実行できるエージェントおよびコマンドだけを対象** とします。

- `agent-runner` が持つエージェント／ジョブ定義の一覧は、「その環境で動く全エージェントのカタログ」ではなく、**非対話モードで安全に実行可能と確認・許可されたリスト** です。
- 対話セッション（壁打ち AI）や、権限・通信・作業範囲を安全に隔離できないエージェントの実行・管理は対象外とし、上位のアプリケーションや呼び出し側の責務とします。

## 対応状況

- **対象 OS**: macOS / Linux（Windows は対象外）
- **配布プロファイル対応 CLI**:
  - **Codex CLI** / **Claude Code** / **GitHub Copilot CLI**（詳細は [examples/jobs/README.md](examples/jobs/README.md) および [docs/usage.md](docs/usage.md)）
- **非対応・今後の検討**:
  - **agy（Google Antigravity CLI）**: ワークスペースの MCP 無条件起動およびサンドボックス制約により配布対象外としています。
  - **ローカル LLM 対応**: 初回公開版では対象外です（今後の検討事項）。

---

## Quickstart（最小構成で試す）

最小の定義ファイル（[examples/jobs/minimal.json](examples/jobs/minimal.json)）を使って、ローカルで 1 件ジョブを実行する手順です。

### 1. バイナリの用意

GitHub Releases のアーカイブを使う場合は、展開したディレクトリへ移動して手順 2 に進みます（`agent-runner` 本体と `examples/`・`docs/` が入っています）。

ソースからビルドする場合に必要なもの: Go `1.27.5`、Git

```bash
git clone https://github.com/crelua/agent-runner.git
cd agent-runner
CGO_ENABLED=0 go build -trimpath -o ./agent-runner ./cmd/agent-runner
```

### 2. 作業領域と最小ジョブ定義の準備

```bash
mkdir -p /tmp/ar-demo/workspace
cp examples/jobs/minimal.json /tmp/ar-demo/jobs.json
(umask 077 && openssl rand -hex 32 > /tmp/ar-demo/token)
```

データディレクトリ（`/tmp/ar-demo/data`）は `serve` が初回起動時に権限 `0700` で作成します。自分で作る場合も `0700` にしてください（それ以外の権限では起動を拒否します）。

`/tmp/ar-demo/jobs.json` を開き、2 箇所のプレースホルダを実パスへ書き換えます（`cat` のパスは `command -v cat` で確認してください）。

- `executable`: `/bin/cat`（環境に応じた `cat` の絶対パス）
- `baseDir`: `/tmp/ar-demo/workspace`

### 3. 環境変数の設定とサーバー起動

```bash
export AGENT_RUNNER_PORT=18080
export AGENT_RUNNER_DATA_DIR=/tmp/ar-demo/data
export AGENT_RUNNER_CONFIG=/tmp/ar-demo/jobs.json
IFS= read -r AGENT_RUNNER_TOKEN < /tmp/ar-demo/token && export AGENT_RUNNER_TOKEN

./agent-runner serve
```

### 4. ジョブの投入と結果確認（別ターミナル）

手順 1 と同じディレクトリで、サーバーと同じポートとトークンを設定します。`ar_curl` は、トークンをコマンドライン引数に出さずに `curl` へ渡す関数です。

```bash
export AGENT_RUNNER_PORT=18080
IFS= read -r AGENT_RUNNER_TOKEN < /tmp/ar-demo/token && export AGENT_RUNNER_TOKEN
ar_curl() { printf 'header = "Authorization: Bearer %s"\n' "$AGENT_RUNNER_TOKEN" | curl --config - -fsS --noproxy '*' "$@"; }

# 生存確認
ar_curl "http://127.0.0.1:${AGENT_RUNNER_PORT}/healthz"

# ジョブ投入
./agent-runner submit \
  --type echo-stdin \
  --idempotency-key quickstart-001 \
  --param name=world
```

返却されたジョブ ID（`{"id":"1",...}` の `id`。初回は `1`）を指定して状態を確認します。

```bash
JOB_ID=1
ar_curl "http://127.0.0.1:${AGENT_RUNNER_PORT}/jobs/${JOB_ID}"
```

`state` が `succeeded` になったら、ジョブの出力をログファイルで確認します（API は出力そのものを返しません）。`Hello, world!` と表示されれば成功です。

```bash
cat "/tmp/ar-demo/data/logs/${JOB_ID}.log"
```

サーバーは起動した端末で `Ctrl-C` を押すと停止します。

本格的な運用手順（固定プロファイル、GitHub Actions self-hosted runner 連携、`launchd` 常駐、セキュリティ境界の確認事項など）は [docs/usage.md](docs/usage.md) を参照してください。

---

## 配布物（コピーして使う例）

- `examples/jobs/`: [公式プロファイル設定と CLI 別の生成サンプル](examples/jobs/README.md)、および最小サンプル [minimal.json](examples/jobs/minimal.json)
- `examples/workflows/`: self-hosted runner 向けの投入ワークフローと認可スクリプト
- `examples/launchd/`: macOS の LaunchAgent 例と起動ラッパー
- `examples/systemd/`: Linux の systemd ユニット例（[手順](examples/systemd/README.md)）

## ドキュメント

- 導入・運用ガイド: [docs/usage.md](docs/usage.md)
- 基本設計: [docs/architecture.md](docs/architecture.md)
- セキュリティポリシー: [SECURITY.md](SECURITY.md)
- セキュリティリスク受容台帳: [docs/security-risk-register.md](docs/security-risk-register.md)
- プロジェクト固有規約: [.agents/project.md](https://github.com/crelua/agent-runner/blob/main/.agents/project.md)
- 共通行動規範: [AGENTS.md](https://github.com/crelua/agent-runner/blob/main/AGENTS.md)
- 共通コーディング規約: [docs/coding-guidelines.md](docs/coding-guidelines.md)
- Go コーディング規約: [docs/go-coding-guidelines.md](docs/go-coding-guidelines.md)
- 開発ワークフロー規約: [docs/development-workflow.md](docs/development-workflow.md)

## ライセンス

[MIT License](LICENSE)

GitHub Releases のアーカイブには、バイナリに組み込まれる第三者ソフトウェアのライセンスを `THIRD_PARTY_LICENSES/` に同梱します。
