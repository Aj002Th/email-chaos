# Changelog

All notable changes to `mail-chaos` are documented in this file.

## v0.0.1 - 2026-12-24

Initial public release.

### Features

- In-memory mailbox core shared across IMAP, EWS, and Graph protocols.
- IMAP server built on upstream `github.com/emersion/go-imap/v2` with LOGIN/PLAIN/XOAUTH2, STARTTLS/implicit TLS, mailbox operations, FETCH sections, SEARCH, STORE, COPY/MOVE, UIDPLUS, EXPUNGE, IDLE updates.
- EWS SOAP 1.1/1.2 subset: folder/message reads and writes, attachments, sync cursors, subscriptions/events, Basic/Bearer/NTLMv2 authentication.
- Graph v1.0-style REST/OData subset: folders, messages, attachments, `$value`, `$filter/$select/$top/$skip/$count/$orderby`, delta, `$batch`, and OAuth token grants.
- Config-driven fault injection and mail generation with YAML validation, per-domain profiles, hot reload, structured logging, Prometheus metrics, and optional read-only admin endpoints.
- Deterministic streaming MIME/message generator with sparse initial mailboxes and large-message memory tests.

### Documentation and tooling

- Configuration, protocol compatibility, operations, testing, and client overview docs.
- Makefile quality gates: race tests, vet, black-box E2E, fuzz smoke, benchmarks, private-dependency check.
- GitHub Actions CI and tag-triggered release workflow producing checksummed archives for Linux/macOS/Windows.
