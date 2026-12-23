# Security Policy

## 脆弱性の報告方法

`agent-runner` に関するセキュリティ上の脆弱性を発見した場合は、**公開の Issue や Pull Request には投稿せず**、GitHub の **Security Advisories（Private vulnerability reporting）** から非公開でご報告ください。

- リポジトリの **Security** タブ → **Advisories** → **Report a vulnerability**

### 報告に含めていただきたい情報

調査と修正を迅速に進めるため、可能な範囲で以下の情報をご記載ください。

- 影響を受けるバージョンまたはコミットハッシュ
- 対象となるコンポーネント・設定（`serve` / `submit` / ジョブ定義 / ワークフロー例など）
- 再現手順または検証コード（PoC）
- 想定される影響範囲（権限昇格、任意コマンド実行、情報漏洩など）

## 信頼境界と既知のリスク前提

本ソフトウェアは「単一ローカルユーザー権限・`127.0.0.1` 閉域受付」を基本の信頼境界として設計されています。設計上の前提および運用上の受容済みリスクについては、以下をご参照ください。

- [基本設計（セキュリティと信頼境界）](docs/architecture.md)
- [導入・運用ガイド（前提と信頼境界）](docs/usage.md)
- [セキュリティリスク受容台帳](docs/security-risk-register.md)
