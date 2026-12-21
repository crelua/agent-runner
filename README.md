# agent-runner

指定された非対話の工程（AI CLI・生成ジョブ・コマンド）を、重複なく・安全に・確実に実行管理するローカル実行ランナー（Go）。

## 使い方

導入・運用の手順は [docs/usage.md](docs/usage.md) にまとめています。ビルド、5 つの環境変数、固定プロファイルと工程別ルートの設定、ジョブ定義と認可表の生成・照合、REQ-0003 からの移行、フォアグラウンド起動、API（`/healthz`・`/jobs`・`/jobs/{id}`・`/jobs/{id}/cancel`）と `agent-runner submit`、GitHub Actions の 2 つの入口（手動起動・ラベル付与）、macOS `launchd` での常駐、投入枠の運用、ファイアウォール・トークン・ログ・`RLIMIT_NOFILE` の運用事項を扱います。

配布物（コピーして使う例）:

- `examples/jobs/`: [公式プロファイル設定と CLI 別の生成サンプル](examples/jobs/README.md)
- `examples/workflows/`: self-hosted runner 向けの投入ワークフローと認可スクリプト
- `examples/launchd/`: macOS の LaunchAgent 例と起動ラッパー

## ドキュメント

- 導入・運用ガイド: [docs/usage.md](docs/usage.md)
- 基本設計: [docs/architecture.md](docs/architecture.md)
- プロジェクト固有規約: [.agents/project.md](.agents/project.md)
- 共通行動規範: [AGENTS.md](AGENTS.md)
- 共通コーディング規約: [docs/coding-guidelines.md](docs/coding-guidelines.md)
- Go コーディング規約: [docs/go-coding-guidelines.md](docs/go-coding-guidelines.md)
- 開発ワークフロー規約: [docs/development-workflow.md](docs/development-workflow.md)
- セキュリティリスク受容台帳: [docs/security-risk-register.md](docs/security-risk-register.md)
