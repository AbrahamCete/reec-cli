# reec-cli

Standalone, zero-dependency Go 1.24 CLI and hardened read-only stdio MCP server for Spain's
official clinical trials registry, **REec** (AEMPS, `https://reec.aemps.es/reec/public/web.html`).

REec lists **clinical trials authorized in Spain** (EUCT / EudraCT identifiers, sponsors, drugs,
phases, sites, ethics committees, and official filter catalogs). It is **not** CIMA: CIMA is the
AEMPS catalogue of commercially marketed medicines (`cima.aemps.es`). Use this tool for clinical
trial data, not for medicine leaflets or commercial product authorizations.

## Features

- **Zero external dependencies**: Go 1.24 standard library only (`CGO_ENABLED=0`, embedded `time/tzdata`, zero `require` lines in `go.mod`).
- **Strictly read-only**: keyless HTTP requests only; zero disk writes, no downloads, no background services.
- **Honest data normalization**: live-verified ARISE search schema, full cookie-bound study details assembled from seven detail endpoints, deterministic local pagination (`--limit`, `--offset`) with exact `total_results`, `returned`, and `has_more`, and single-pass strict JSON validation (duplicate keys, unpaired surrogates, depth/token/key caps).
- **Live-verified byte decoding**: `/reec/arise/search` is labelled `text/plain;charset=ISO-8859-1`; the client uses the bytes as UTF-8 when valid (live responses are ASCII JSON with `\u` escapes) and falls back to a zero-dependency ISO-8859-1 decoder when raw Latin-1 bytes appear.
- **Ephemeral study sessions**: `study` creates a fresh in-memory cookie jar per call, scoped to that single call and same-origin host, allows only the expected same-origin redirect `/reec/estudio/<euct>` -> `/reec/public/detail.html`, and never persists or shares `JSESSIONID`.
- **JSON-first CLI with sanitized `--human` mode**: structured JSON by default, ANSI/C1/BiDi-sanitized output with `--human`, `Source:` footer, loopback notice, and stable exit codes (`0/1/2/3`).
- **Hardened stdio MCP server (`reec mcp`)**: 4 read-only tools with explicit boolean annotations, strict 3-phase handshake, symmetric 2 MiB frame caps (excluding the trailing newline), 8 MiB outbound budget and 1 MiB byte-accounted ingress queue, active request-ID reservation through writer completion, safe shutdown, and pre-I/O validation.

## Installation

Build from source (Go 1.24+):

```bash
CGO_ENABLED=0 go build -o reec ./cmd/reec
```

Prebuilt `linux`, `darwin`, and `windows` (`amd64`/`arm64`) binaries are published via GoReleaser.

## CLI Usage

```bash
# Count clinical trials registered in REec (live-verified: 12,202)
reec count
reec count --human

# Search clinical trials (local pagination over the complete ARISE result array)
reec search melanoma --limit 25 --offset 0
reec search "cáncer de mama" --limit 10 --human

# Fetch one study by EUCT / EudraCT identifier (ephemeral session cookie)
reec study 2023-508832-68-00
reec study 2023-508832-68-00 --human

# List official REec filter catalogs (CCAA, therapeutic areas, ATC codes, hospitals)
reec filters
reec filters --human

# Version and help
reec version
reec help study
```

### Exit Codes

| Code | Meaning |
|---:|---|
| `0` | Success |
| `1` | Upstream, network, response-shape, or output write error |
| `2` | Validation, flag, or configuration error |
| `3` | Resource or record not found |

## MCP Server (`reec mcp`)

Configure your MCP client to launch the binary over stdio:

```json
{
  "command": "reec",
  "args": ["mcp"]
}
```

Exposed read-only tools (all marked `readOnlyHint: true`, `destructiveHint: false`, `idempotentHint: true`, `openWorldHint: true`):

- `reec_count` — Count all clinical trials currently registered in REec.
- `reec_search_trials` — Search REec clinical trials by query with local `limit` (1..200) and `offset` pagination.
- `reec_get_study` — Fetch full details for one study by EUCT / EudraCT identifier (`YYYY-NNNNNN-NN` or `YYYY-NNNNNN-NN-NN`).
- `reec_list_filters` — List the official CCAA, therapeutic area, ATC code, and hospital filter catalogs.

## Data Sources, Attribution, and Legal Notice

All data is fetched directly from Spain's AEMPS REec registry (`https://reec.aemps.es`):

- `POST /reec/buscador/count` — total registered clinical trials.
- `GET /reec/arise/search?q=<term>&correct_query=false` — full ARISE JSON result set (no upstream pagination).
- `GET /reec/estudio/<euct>` -> `POST /reec/detalle/getDetail{Identifiacion,Informacion,Organismo,Medicamentos,Fases,Centro,Ceim}ByIdEstudio` — per-study details bound to a per-call `JSESSIONID` session.
- `POST /reec/buscador/get{CCAA,AreasTerapeuticas,CodigosATC,Hospitales}` — official filter catalogs (`getHospitales` requires `ccaa=0&prov=0&muni=0` for the full list).

**Attribution**: REec data is published by the Agencia Española de Medicamentos y Productos Sanitarios
(AEMPS). Reuse is subject to the AEMPS legal notice (`https://www.aemps.gob.es/aviso-legal/`), which
authorizes reproduction with express attribution to the source and requires citing the last update
date of the reused documents. Every result includes a `source` object with provider, registry URL,
legal notice URL, and attribution text, and `--human` output prints a `Source:` footer.

**Update notice**: trial counts, statuses, sites, and filters change as AEMPS updates REec. Each
response includes `retrieved_at` (UTC RFC3339) so consumers can cite when data was retrieved.
Observed live values at build time: `count` = 12,202; `search melanoma` = 1,380 results; study
`2023-508832-68-00` = tisotumab vedotin in cervical cancer.

## Network, Session, and Security Hardening

- Honest `User-Agent: reec-cli/0.1 (+https://github.com/AbrahamCete/reec-cli)`.
- `REEC_BASE_URL` is restricted strictly to loopback origins (`localhost`, `127.0.0.1`, `[::1]`, case-insensitive), disables proxies, enforces a `net/netip` loopback-only dialer, and fails closed (exit `2`) when explicitly set to a blank or non-loopback value.
- 16 MiB HTTP response body cap; zero retries on `403`/`429`/`404`/`500`/`502`/`504`/TLS/decompression errors; at most one bounded retry on `503` (`Retry-After <= 5s`, overflow-checked, fail-closed on blank/conflicting/>5s) or transient network errors.
- Only the allowlisted same-origin redirect `/reec/estudio/<euct>` -> `/reec/public/detail.html` is followed; all other redirects are rejected. Same-origin redirects to `/reec/public/web.html` map to `not_found` (exit `3`).
- Error diagnostics strip control/BiDi runes first, then redact URLs, `JSESSIONID`, `Cookie`/`Set-Cookie`, and `Bearer`/credential-like tokens.
- JSON-RPC frames: whole-frame UTF-8/JSON validation before parsing, duplicate-key and unpaired-surrogate rejection, root-inclusive depth 64, token/key/member caps, C1/BiDi wire escaping, and bounded EOF drain.

## Testing

```bash
gofmt -l .
go vet ./...
go test -race -cover -count=1 ./...

GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go test -c -o /tmp/reec-cmd.test.exe ./cmd/reec

# Opt-in live integration verification against reec.aemps.es:
REEC_LIVE=1 go test -v -count=1 -run TestLive ./...
```

## License

MIT License. Copyright (c) 2026 AbrahamCete.
