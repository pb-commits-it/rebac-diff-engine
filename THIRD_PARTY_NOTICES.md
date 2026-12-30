# Third-Party Notices

This repository (`rebac-diff-engine`) is licensed under the MIT License (`LICENSE`).
It bundles third-party font software under the SIL Open Font License 1.1 and depends on
third-party Go modules listed in `go.mod`.

## Bundled Font Software (`assets/fonts/` and embedded in `assets/*.svg`)

All bundled WOFF2 font files are licensed under the **SIL Open Font License 1.1**
(`http://scripts.sil.org/OFL`). Verbatim license texts are distributed alongside the font
binaries in `assets/fonts/`:

| Font Family | Files | Copyright Notice | License & Modification Disclosure |
|---|---|---|---|
| **Inter Tight** | `assets/fonts/inter-tight-latin-400-normal.woff2`, `assets/fonts/inter-tight-latin-600-normal.woff2` | Copyright 2022 The Inter Project Authors | SIL Open Font License 1.1 (`assets/fonts/LICENSE-inter-tight.txt`); 482-glyph Latin subset; no Reserved Font Name |
| **Instrument Serif** | `assets/fonts/instrument-serif-latin-400-normal.woff2` | Copyright 2022 The Instrument Serif Project Authors | SIL Open Font License 1.1 (`assets/fonts/LICENSE-instrument-serif.txt`); 220-glyph Latin subset; no Reserved Font Name |
| **Plate Mono** | `assets/fonts/plate-mono-latin-400-normal.woff2`, `assets/fonts/plate-mono-latin-600-normal.woff2` | Copyright 2017 IBM Corp. All rights reserved. | SIL Open Font License 1.1 (`assets/fonts/LICENSE-plate-mono.txt`); 280-glyph Latin-subset Modified Version derived from upstream IBM Plex Mono and renamed to `Plate Mono` per SIL OFL 1.1 Section 3 (no Reserved Font Name used) |

The SVG diagrams in `assets/*.svg` embed these WOFF2 fonts as `data:font/woff2;base64,...`
resources without external network requests and include an XML `<metadata>` notice citing
their copyrights and the SIL Open Font License 1.1.

## Go Module Dependencies (`go.mod`)

### Direct Dependencies

| Module | Version | License | Copyright Notice |
|---|---|---|---|
| `github.com/jackc/pgx/v5` | `v5.13.0` | MIT | Copyright (c) 2013-2021 Jack Christensen |
| `modernc.org/sqlite` | `v1.64.0` | BSD-3-Clause (SQLite C source: Public Domain; see module `LICENSE-3RD-PARTY.md`) | Copyright (c) 2017 The Sqlite Authors |

### Indirect Dependencies

| Module | Version | License | Copyright Notice |
|---|---|---|---|
| `github.com/dustin/go-humanize` | `v1.1.0` | MIT | Copyright (c) 2005-2008 Dustin Sallings |
| `github.com/google/uuid` | `v1.6.0` | BSD-3-Clause | Copyright (c) 2009, 2014 Google Inc. |
| `github.com/jackc/pgpassfile` | `v1.0.0` | MIT | Copyright (c) 2019 Jack Christensen |
| `github.com/jackc/pgservicefile` | `v0.0.0-20240606120523-5a60cdf6a761` | MIT | Copyright (c) 2020 Jack Christensen |
| `github.com/jackc/puddle/v2` | `v2.2.3` | MIT | Copyright (c) 2018 Jack Christensen |
| `github.com/mattn/go-isatty` | `v0.0.24` | MIT | Copyright (c) Yasuhiro MATSUMOTO |
| `github.com/ncruces/go-strftime` | `v1.1.0` | MIT | Copyright (c) 2022 Nuno Cruces |
| `github.com/remyoudompheng/bigfft` | `v0.0.0-20230129092748-24d4a6f8daec` | BSD-3-Clause | Copyright (c) 2012 The Go Authors |
| `golang.org/x/sync` | `v0.24.0` | BSD-3-Clause | Copyright 2009 The Go Authors |
| `golang.org/x/sys` | `v0.49.0` | BSD-3-Clause | Copyright 2009 The Go Authors |
| `golang.org/x/text` | `v0.41.0` | BSD-3-Clause | Copyright 2009 The Go Authors |
| `modernc.org/libc` | `v1.80.1` | BSD-3-Clause (see module `LICENSE-3RD-PARTY.md`) | Copyright (c) 2017 The Libc Authors |
| `modernc.org/mathutil` | `v1.7.1` | BSD-3-Clause | Copyright (c) 2014 The mathutil Authors |
| `modernc.org/memory` | `v1.12.1` | BSD-3-Clause | Copyright (c) 2017 The Memory Authors |
