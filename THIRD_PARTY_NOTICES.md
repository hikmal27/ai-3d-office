# Third-Party Notices

AI 3D Office includes software developed by third parties. This file lists those
components, their licenses, and the notices their licenses require.

The full license text of each npm package ships inside that package
(`node_modules/<package>/LICENSE`). When a production artifact (a Docker image, a
tarball) does not include `node_modules`, this file must ship with it instead.

_Last updated: 2026-12-19, against `package-lock.json` on branch `chore/audit-fix`._

---

## 1. Upstream project: Hermes Virtual Office

AI 3D Office is a fork of **Hermes Virtual Office**
(https://github.com/JuniorXcoder/hermes-virtual-office). The 3D office scene,
avatars, furniture, navigation, and UI components come from that project.

All 3D content is procedural: geometry, avatars, and materials are generated in
code (`src/lib/office/*`). The upstream repository contains **no** model, texture,
font, or audio asset files, so no separate asset licenses apply.

```
MIT License

Copyright (c) 2026 Hermes Virtual Office Contributors

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```

---

## 2. Runtime dependencies

These packages run in the browser bundle or in the Next.js server at runtime.

| Package | Version | License | Copyright |
|---|---|---|---|
| next | 15.5.31 | MIT | Copyright (c) 2025 Vercel, Inc. |
| @next/env | 15.5.31 | MIT | See package LICENSE (next.js project) |
| styled-jsx | 5.1.6 | MIT | Copyright (c) 2016-present Vercel, Inc. |
| client-only | 0.0.1 | MIT | No copyright line in package |
| @swc/helpers | 0.5.15 | Apache-2.0 | See package LICENSE (swc project) |
| react | 19.3.0 | MIT | Copyright (c) Meta Platforms, Inc. and affiliates. |
| react-dom | 19.3.0 | MIT | Copyright (c) Meta Platforms, Inc. and affiliates. |
| scheduler | 0.28.0 | MIT | Copyright (c) Meta Platforms, Inc. and affiliates. |
| three | 0.171.0 | MIT | Copyright © 2010-2024 three.js authors |
| zustand | 5.0.15 | MIT | Copyright (c) 2019 Paul Henschel |
| postcss | 8.5.35 | MIT | Copyright 2013 Andrey Sitnik |
| nanoid | 3.3.20 | MIT | Copyright 2017 Andrey Sitnik |
| picocolors | 1.1.1 | ISC | Copyright (c) 2021-2024 Oleksii Raspopov, Kostiantyn Denysov, Anton Verinov |
| source-map-js | 1.3.0 | BSD-3-Clause | Copyright (c) 2009-2011, Mozilla Foundation and contributors |
| caniuse-lite | 1.0.30001812 | CC-BY-4.0 | See attribution below |

Three.js add-ons used from the `three` package: `OrbitControls`,
`RoundedBoxGeometry`, `CSS2DRenderer`, all under the same MIT license.

### Optional native dependency: sharp / libvips

`next` declares `sharp` as an optional dependency for image optimization. AI 3D
Office does not use `next/image`, but npm installs `sharp` by default.

| Package | Version | License |
|---|---|---|
| sharp | 0.35.6 | Apache-2.0 |
| @img/sharp-* (platform binaries) | 0.35.6 | Apache-2.0 |
| @img/sharp-libvips-* (libvips) | 1.3.5 | **LGPL-3.0-or-later** |
| @img/sharp-wasm32 | 0.35.6 | Apache-2.0 AND LGPL-3.0-or-later AND MIT |
| @img/colour | 1.1.0 | MIT |
| detect-libc | 2.1.2 | Apache-2.0 |
| semver | 7.8.6 | ISC |

**libvips** (https://github.com/libvips/libvips) is distributed unmodified as a
dynamically linked shared library under LGPL-3.0-or-later. Its source code is
available at https://github.com/lovell/sharp-libvips and
https://github.com/libvips/libvips. You may replace the library with a modified
version of your own, as the LGPL allows.

Production images that do not need image optimization may leave `sharp` out
entirely. In that case the entries in this subsection do not apply.

### Attribution: caniuse-lite (CC-BY-4.0)

Browser support data from **Can I use** (https://caniuse.com) by Alexis Deveria,
packaged as `caniuse-lite` by Ben Briggs and contributors. Licensed under
Creative Commons Attribution 4.0 International
(https://creativecommons.org/licenses/by/4.0/).

---

## 3. Build-time and development dependencies

These packages are used to build or test the project. They are not shipped in the
browser bundle or needed by the production server.

| Package | License | Copyright |
|---|---|---|
| typescript | Apache-2.0 | Copyright (c) Microsoft Corporation |
| tslib | 0BSD | Copyright (c) Microsoft Corporation |
| tailwindcss, @tailwindcss/postcss, @tailwindcss/node, @tailwindcss/oxide (+ platform binary) | MIT | Copyright (c) Tailwind Labs, Inc. |
| lightningcss (+ platform binary) | MPL-2.0 | See package LICENSE (Parcel project) |
| tsx | MIT | Copyright (c) Hiroki Osame |
| esbuild (+ platform binary) | MIT | Copyright (c) 2020 Evan Wallace |
| @next/swc-* (platform binary) | MIT | See package LICENSE (next.js project) |
| @types/node, @types/react, @types/react-dom, @types/three, @types/stats.js, @types/webxr | MIT | Copyright (c) Microsoft Corporation |
| @webgpu/types | BSD-3-Clause | Copyright 2022 WebGPU Developers |
| @tweenjs/tween.js | MIT | Copyright (c) 2010-2012 Tween.js authors |
| fflate | MIT | Copyright (c) Arjun Barrett |
| meshoptimizer | MIT | Copyright (c) 2016-2022 Arseny Kapoulkine |
| @jridgewell/* (gen-mapping, remapping, resolve-uri, sourcemap-codec, trace-mapping) | MIT | Copyright Justin Ridgewell |
| magic-string | MIT | Copyright 2018 Rich Harris |
| enhanced-resolve, tapable | MIT | Copyright JS Foundation and other contributors |
| jiti | MIT | Copyright (c) Pooya Parsa |
| graceful-fs | ISC | Copyright (c) 2011-2022 Isaac Z. Schlueter, Ben Noordhuis, and Contributors |
| @alloc/quick-lru | MIT | Copyright (c) Sindre Sorhus |
| @emnapi/runtime | MIT | Copyright (c) 2021-present Toyobayashi |
| csstype | MIT | Copyright (c) 2017-2018 Fredrik Nicol |
| undici-types | MIT | Copyright (c) Matteo Collina and Undici contributors |
| fsevents (macOS only) | MIT | Copyright (C) 2010-2020 Philipp Dunkel, Ben Noordhuis, Elan Shankar, Paul Miller |

**lightningcss (MPL-2.0)** is used unmodified as a build tool. Its source code is
available at https://github.com/parcel-bundler/lightningcss.

---

## 4. License summary

| License | Copyleft? | Obligation for AI 3D Office |
|---|---|---|
| MIT, ISC, BSD-3-Clause, 0BSD | No | Keep copyright and license notices |
| Apache-2.0 | No | Keep notices; state changes if modified (none are) |
| CC-BY-4.0 | No | Attribution (§2) |
| MPL-2.0 | File-level, weak | Unmodified build tool; source link provided |
| LGPL-3.0-or-later | Library-level, weak | Unmodified, dynamically linked; source link provided; optional |

No GPL or AGPL licensed components are included.

---

## 5. Keeping this file current

Regenerate this list whenever `package-lock.json` changes:

```bash
npm ls --all --parseable | tail -n +2 | sort -u
```

Read `license` from each listed package's `package.json`. Also add entries here for
the Go API (`apps/api`) and Python AI engine (`apps/ai-engine`) dependencies once
those services exist, and for any 3D asset files added to the repository.
