# Security policy

## Supported scope

This branch targets Ledgerline 2.0.0. Version 0.8.1 talks to a different API. Do not mix databases, storage buckets, client state or sync roots across these versions.

## Trust boundaries

* Use HTTPS for the server. The CLI requires TLS 1.3 for remote connections. Verify the server address before pairing. The loopback HTTP exception is for local testing.
* The web profile approves a device. Keep pairing codes, tokens, recovery material and the vault passphrase private. The OS keychain protects stored credentials. A cached vault key is tied to the current session and vault envelope. A compromised local account can still access decrypted content.
* The server sees account and device information, operation timing, encrypted lengths, version numbers and opaque blob references. Scoped manifests and content are encrypted locally. Integrity failures require investigation. Do not overwrite a degraded store.
* Protect local exports, sync directories, settings, audit logs, optional import logs and private temporary import files. Decrypted data may persist after interruption. Command arguments, including task titles, can appear in process lists and shell history.
* Treat local image tools and the optional loopback ML service as trusted processors. Use HTTPS for external Immich sources. Do not forward the WebDAV port or share its generated password. Revocation cannot recall files already downloaded.
* Keep backups outside sync roots. Test recovery before enabling any deletion option.

## Reporting

Send a private report to the repository owner via GitHub private vulnerability reporting when available, or email malte.kiefer@kiefer-networks.de. Include the affected commit, platform and reproduction with synthetic data. Never include a real token, passphrase, recovery code, vault key, photo or user database.
