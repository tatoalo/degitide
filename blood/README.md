# degitide-export (Blood)

A small native Blood helper that renders the Degitide transaction-history PDF.
It is invoked by `internal/server` as `degitide-export`, with one JSON request
on stdin and the finished PDF on stdout. The Go renderer remains as a fallback
when the helper is not installed.

## Build and test

Requires [Blood](https://github.com/anomalyco/blood) 0.0.27+ (Linux x86-64/arm64
or macOS arm64) and Clang 16+.

```sh
cd blood
blood test
blood build degitide_export.main -o ../bin/degitide-export
```

From the repository root:

```sh
DEGITIDE_EXPORT_HELPER="$PWD/bin/degitide-export" go test ./internal/server -run 'Export'
```

## Why this piece

The Go PDF renderer (`gopdf`) is the only CPU-bound request path in Degitide
that was large enough to profile clearly: a 5,000-row export took ~450 ms on
the development machine. The Blood helper lays out and writes the PDF directly
with standard Helvetica Type 1 fonts and Flate-compressed streams, taking
~20–30 ms for the same export (plus a few milliseconds of JSON/process
boundary), and produces a smaller file.

The rest of Degitide's latency is browser/network I/O, SQLite, or small
per-request work where crossing the process boundary would cost more than it
saves.
