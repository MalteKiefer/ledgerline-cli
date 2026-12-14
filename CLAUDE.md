# Ledgerline CLI development

This branch targets the encrypted web application at v2.0.0. The historical [0.8.1 manual](https://github.com/MalteKiefer/ledgerline-cli/blob/v0.8.1/CLAUDE.md) describes the earlier REST application. Consult README.md for supported commands and SECURITY.md for trust boundaries. Maintain CHANGELOG.md with relevant changes.

## Protocol

The web repository defines the contract in routes/api.php, resources/js/vault.js and resources/js/shared. Use a paired device for authentication. Keep the token separate from vault unlock. Never send decrypted records, keys, photos or per collection counts to the Ledgerline API.

* cmd contains the Cobra commands. internal/api implements device, sealed root, batch and blob transport.
* internal/session, internal/certpin and internal/vault handle credentials, trust and local unlock.
* internal/crypto, internal/canonicaljson and internal/shard implement framing, canonicalization, scoped roots and integrity. Preserve unknown fields across edits and retries. Fail closed on missing or invalid data.
* internal/files and internal/gallery manage sharded records. internal/webdavfs serves a local read only view. internal/ml is an optional loopback integration.
* internal/manifeststore handles single root stores. Internal packages alone do not imply public commands.

## Verification

Run the checks in README.md. Exercise both directions of the web contract when serialization changes. Test cancellation, bad authentication, version conflicts and missing shards before changing upload or sync code. Never use live credentials in tests. Regenerate sbom.json with make sbom after dependency changes. Release tags are separate from routine branch builds.
