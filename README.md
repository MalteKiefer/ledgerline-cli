# Ledgerline CLI

Console client for [Ledgerline 2.0.0](https://github.com/MalteKiefer/Ledgerline/releases/tag/v2.0.0). Files, gallery originals, previews and tasks are encrypted on the device. The device token and vault passphrase have different purposes. A token alone cannot open a vault.

## Before upgrading

Use a fresh Ledgerline 2 installation and a separate local configuration directory. Keep the original data and backups. This branch does not migrate a finance database, plaintext media, earlier sync state or a version 0.8.1 session. Stop any previous sync service first. Verify downloads in an empty directory before pointing sync at important files.

This is a breaking CLI change. The previous Windows tray, Explorer actions, top level sync profiles, WebDAV writes, sharing, archive and other commands that depended on plaintext REST endpoints are unavailable. Use the web application for management operations outside the command list. The [previous client](https://github.com/MalteKiefer/ledgerline-cli/tree/v0.8.1) belongs to its original server version.

## Build and connect

Install Go 1.27.5 or later and enable the system keychain. On Linux this requires an unlocked Secret Service session. Build from the checkout with `make build`. The examples assume the binary is on PATH.

```sh
export PATH="$PWD/bin:$PATH"
export LEDGERLINE_CLI_CONFIG_DIR="$HOME/.config/ledgerline-v2"
ledgerline-cli auth login --server https://your-ledgerline.example
ledgerline-cli auth status
ledgerline-cli auth unlock --remember 1h
```

Generate a pairing code in the web profile, paste it at the prompt and approve the device in the browser. The code can also be supplied on standard input. Enter the vault passphrase locally. Unlock is optional. Its default cache lifetime is 24 hours. Run `auth lock` to clear the cached key and `auth logout` to disconnect.

## Commands

```sh
ledgerline-cli files ls
ledgerline-cli files upload ./report.pdf --remote Documents
ledgerline-cli files download Documents -o ./export
ledgerline-cli files sync --map Documents:./documents --conflict keep-both
ledgerline-cli files webdav
ledgerline-cli gallery upload --folder ./photos -r
ledgerline-cli gallery upload --google-photos -z ./takeout.zip
ledgerline-cli gallery import --help
ledgerline-cli gallery download --help
ledgerline-cli todo ls
ledgerline-cli audit --help
```

* Sync is bidirectional. Inspect `files sync --help` before selecting a deletion policy. Service mode checks device authorization and vault state every 30 seconds. Restart it after a failed online verification.
* WebDAV serves a read only view at `127.0.0.1:9800` by default. Use the displayed session password. Stop the process to close the mount. Each active download may hold an entire decrypted file in memory.
* Uploads use memory for plaintext and encrypted buffers. Files and gallery blobs above 8 MiB use multipart storage and require an S3 compatible backend. The client limits a single encrypted blob to 4 GiB. Keep parallelism low for large media.
* JPEG, PNG and GIF previews work in Go. Install ImageMagick for HEIC, WebP and additional metadata processing. The web client can finish supported pending work. Use `--ml` only with a trusted Immich ML service at `http://127.0.0.1:3003`. This passes image data to the local service. Keep originals until you verify your exports.

## Verification

Run `make check`, `make lint`, `make sbom-verify` and `make repro-verify`. For interoperation tests, install the JavaScript dependencies in a trusted Ledgerline checkout and run the following command with Node available.

```sh
LEDGERLINE_WEB_DIR="$HOME/Entwicklung/Ledgerline" go test -count=1 ./internal/conformance -run TestWebInterop
```

The test creates synthetic key material in memory and exchanges encrypted data with the browser modules. It never uses an account or a network server.

See [SECURITY.md](SECURITY.md), [CHANGELOG.md](CHANGELOG.md) and [LICENSE](LICENSE).
