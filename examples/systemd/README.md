# Linux systemd 常駐例

`agent-runner.service` は、Linux 環境で `agent-runner serve` を `systemd` からフォアグラウンド起動・常駐させるためのユニットファイル例です。起動前のトークンファイル検査には、[examples/launchd/agent-runner-serve.sh](../launchd/agent-runner-serve.sh)（Linux の GNU `stat` にも対応済み）を共通ラッパーとして使用します。

> **確認範囲**: Ubuntu 24.04（systemd 255）の隔離環境で、下記の手順による配置、起動、`SIGTERM` による停止、`journald` へのログ出力を確認しています。実運用のホストでの常駐・OS 再起動後の自動起動・`systemctl --user` での動作は未確認のため、導入先で確認してください。

## 配置と設定

以下はシステムサービスとして動かす例です。`/opt/agent-runner`（管理者所有）に実行ファイルと設定を、`/var/lib/agent-runner`（サービスユーザー所有）にトークンとデータを置きます。[docs/usage.md §3](../../docs/usage.md#3-配置の全体像とトークンの生成) の `AR_PREFIX` と `AR_HOME` にそれぞれ対応します。

1. サービスユーザーとディレクトリを作成します。`data/` は `serve` が初回起動時に権限 `0700` で作成します。

```bash
sudo useradd --system --user-group --home-dir /var/lib/agent-runner --shell /usr/sbin/nologin agent-runner
sudo install -d -m 755 /opt/agent-runner /opt/agent-runner/bin /opt/agent-runner/libexec
sudo install -d -m 750 -o root -g agent-runner /opt/agent-runner/etc
sudo install -d -m 700 -o agent-runner -g agent-runner /var/lib/agent-runner /var/lib/agent-runner/private
```

2. トークンを生成します。ラッパーは、サービスユーザー所有・権限 `0600`・64 桁の 16 進 1 行のファイルだけを受け付けます。

```bash
sudo -u agent-runner sh -c 'umask 077 && openssl rand -hex 32 > /var/lib/agent-runner/private/token'
```

3. バイナリ・ラッパー・ジョブ定義を配置します。リポジトリのルート、またはリリースアーカイブを展開したディレクトリで実行してください。`jobs.json` は、導入先に合わせて作成したジョブ定義です。

```bash
sudo install -m 755 agent-runner /opt/agent-runner/bin/agent-runner
sudo install -m 755 examples/launchd/agent-runner-serve.sh /opt/agent-runner/libexec/agent-runner-serve.sh
sudo install -m 640 -o root -g agent-runner jobs.json /opt/agent-runner/etc/jobs.json
sudo install -m 644 examples/systemd/agent-runner.service /etc/systemd/system/agent-runner.service
```

4. 配置したファイルのマーカーを実パスに置換します。

| ファイル | マーカー | 置換先の例 |
|---|---|---|
| ラッパー | `/ABSOLUTE/PATH/agent-runner/private/token` | `/var/lib/agent-runner/private/token` |
| ラッパー | `/ABSOLUTE/PATH/agent-runner/bin/agent-runner` | `/opt/agent-runner/bin/agent-runner` |
| ユニット | `/ABSOLUTE/PATH/agent-runner/data` | `/var/lib/agent-runner/data` |
| ユニット | `/ABSOLUTE/PATH/agent-runner/jobs.json` | `/opt/agent-runner/etc/jobs.json` |
| ユニット | `/ABSOLUTE/PATH/agent-runner/libexec/agent-runner-serve.sh` | `/opt/agent-runner/libexec/agent-runner-serve.sh` |

```bash
sudo sed -i \
  -e 's#/ABSOLUTE/PATH/agent-runner/private/token#/var/lib/agent-runner/private/token#' \
  -e 's#/ABSOLUTE/PATH/agent-runner/bin/agent-runner#/opt/agent-runner/bin/agent-runner#' \
  /opt/agent-runner/libexec/agent-runner-serve.sh
sudo sed -i \
  -e 's#/ABSOLUTE/PATH/agent-runner/data#/var/lib/agent-runner/data#' \
  -e 's#/ABSOLUTE/PATH/agent-runner/jobs.json#/opt/agent-runner/etc/jobs.json#' \
  -e 's#/ABSOLUTE/PATH/agent-runner/libexec/#/opt/agent-runner/libexec/#' \
  -e 's#/ABSOLUTE/PATH/agent-runner/cli-home#/var/lib/agent-runner/cli-home#' \
  /etc/systemd/system/agent-runner.service
```

5. マーカーが残っていないこと（どちらも `0`）と、ユニットの構文を確認します。

```bash
grep -c '/ABSOLUTE/PATH' /opt/agent-runner/libexec/agent-runner-serve.sh /etc/systemd/system/agent-runner.service
systemd-analyze verify /etc/systemd/system/agent-runner.service
```

`systemctl --user` で動かす場合は、ユニットの `User` / `Group` を削除し、`WantedBy=default.target` に変更して `~/.config/systemd/user/agent-runner.service` に置きます。各ファイルは自分のユーザーが所有する場所に配置し、以下のコマンドは `sudo systemctl` を `systemctl --user` に、`journalctl -u` を `journalctl --user -u` に読み替えてください。

## 起動・確認・停止

```bash
# 有効化と起動
sudo systemctl daemon-reload
sudo systemctl enable --now agent-runner.service

# 状態とログの確認
sudo systemctl status agent-runner.service
sudo journalctl -u agent-runner.service -n 50 --no-pager

# 停止（SIGTERM による Graceful Shutdown）
sudo systemctl stop agent-runner.service
```

## 制約事項

- `agent-runner.service` 内に `AGENT_RUNNER_TOKEN` や外部 API キーなどの秘密情報を記載しないでください。
- 共通ラッパーが読み込む秘密は `AGENT_RUNNER_TOKEN` のみです。`ANTHROPIC_API_KEY` や `COPILOT_GITHUB_TOKEN` を環境変数で渡すジョブ定義を使う場合の制約は [docs/usage.md §9](../../docs/usage.md#9-macos-launchd-で常駐させる) と同じです。
