# agent-runner

指定された非対話の工程（AI CLI・生成ジョブ・コマンド）を、重複なく・安全に・確実に実行管理するローカル実行ランナー（Go 製単一バイナリ）。

## 主な特徴

- **ローカル閉域と認証**: `127.0.0.1` に限定して待ち受け、`Host` / `Origin` 検証と Bearer トークン認証を必須とします。
- **永続キューと直列実行**: SQLite によるジョブ永続化、冪等キー（`idempotencyKey`）による重複投入防止、直列ワーカー（同時実行数 1）での状態管理を行います。
- **許可リスト型の安全な起動**: 設定ファイルに登録された固定実行ファイル・引数配列・`stdin` テンプレートのみを実行します。シェル展開（`sh -c` 等）は行わず、作業ディレクトリの境界検証、環境変数の Allowlist（`envAllow`）、ログの伏せ字（`envRedact`）を備えています。
- **OS・親プロセスへの委任**: 自身でデーモン化やログローテーションは行わず、`agent-runner serve` としてフォアグラウンドで動作します。常駐化は `launchd` / `systemd` 等に委任します。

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

### 1. ビルド

必要なもの: Go `1.27.5`、Git

```bash
git clone https://github.com/crelua/agent-runner.git
cd agent-runner
CGO_ENABLED=0 go build -trimpath -o ./agent-runner ./cmd/agent-runner
```

### 2. 作業領域と最小ジョブ定義の準備

```bash
mkdir -p /tmp/ar-demo/data /tmp/ar-demo/workspace
cp examples/jobs/minimal.json /tmp/ar-demo/jobs.json
```

`/tmp/ar-demo/jobs.json` を開き、2 箇所のプレースホルダを実パスへ書き換えます（`cat` のパスは `command -v cat` で確認してください）。

- `executable`: `/bin/cat`（環境に応じた `cat` の絶対パス）
- `baseDir`: `/tmp/ar-demo/workspace`

### 3. 環境変数の設定とサーバー起動

```bash
export AGENT_RUNNER_PORT=18080
export AGENT_RUNNER_DATA_DIR=/tmp/ar-demo/data
export AGENT_RUNNER_CONFIG=/tmp/ar-demo/jobs.json
export AGENT_RUNNER_TOKEN="$(openssl rand -hex 32)"

./agent-runner serve
```

### 4. ジョブの投入と結果確認（別ターミナル）

サーバーを起動した環境と同じ `AGENT_RUNNER_PORT` と `AGENT_RUNNER_TOKEN` を設定して実行します。

```bash
# 生存確認
curl -fsS -H "Authorization: Bearer $AGENT_RUNNER_TOKEN" \
  "http://127.0.0.1:${AGENT_RUNNER_PORT}/healthz"

# ジョブ投入
./agent-runner submit \
  --type echo-stdin \
  --idempotency-key quickstart-001 \
  --param name=world
```

返却されたジョブ ID（`<job_id>`）を指定して状態と出力を確認します。

```bash
curl -fsS -H "Authorization: Bearer $AGENT_RUNNER_TOKEN" \
  "http://127.0.0.1:${AGENT_RUNNER_PORT}/jobs/<job_id>"
```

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
- プロジェクト固有規約: [.agents/project.md](.agents/project.md)
- 共通行動規範: [AGENTS.md](AGENTS.md)
- 共通コーディング規約: [docs/coding-guidelines.md](docs/coding-guidelines.md)
- Go コーディング規約: [docs/go-coding-guidelines.md](docs/go-coding-guidelines.md)
- 開発ワークフロー規約: [docs/development-workflow.md](docs/development-workflow.md)

## ライセンス

[MIT License](LICENSE)
