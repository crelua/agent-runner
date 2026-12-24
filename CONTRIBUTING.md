# Contributing to agent-runner

`agent-runner` へのコントリビューションを歓迎します。

## Issue と Pull Request の方針

- **セキュリティ脆弱性**: 公開 Issue には投稿せず、[SECURITY.md](SECURITY.md) に従って非公開でご報告ください。
- **バグ報告・機能提案**: 再現手順や背景を添えて Issue を作成してください。
- **プラットフォーム拡張（Windows 対応など）・大きな変更**: 実装前に Issue で方針・信頼境界への影響を相談したうえで Pull Request を作成してください（Windows 対応の現状前提は [docs/security-risk-register.md](docs/security-risk-register.md) の `REQ-0002-RISK-05` を参照）。
- **対象外の領域**: 本体は非対話ジョブの直列実行器に徹する設計のため、デーモン化、GUI、対話セッション、領域固有ロジックの本体組み込みは対象外としています（詳細は [docs/architecture.md](docs/architecture.md)）。

## 開発環境と規約

- **Go ツールチェーン**: `go1.27.5`（[go.mod](go.mod) の `toolchain` と一致させる）
- **静的解析**: `golangci-lint v2.16.0`（[.golangci.yml](.golangci.yml)）
- **コーディング規約**:
  - [docs/coding-guidelines.md](docs/coding-guidelines.md)
  - [docs/go-coding-guidelines.md](docs/go-coding-guidelines.md)

## Pull Request 前のローカル検証

リポジトリルートで以下の検証がすべて通ることを確認してください。

```bash
go build ./...
CGO_ENABLED=0 go build ./...
go test -race ./...
golangci-lint config verify
golangci-lint run ./...
```

## ライセンス

本リポジトリへ提出されたコントリビューションは、[LICENSE](LICENSE)（MIT License）の下で公開されることに同意したものとみなします。
