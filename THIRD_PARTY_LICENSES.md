# 第三方组件许可清单

本仓库引用的第三方组件保持其各自的原始许可，不受本仓库 LICENSE（Apache License 2.0 + 附加条款）约束。各组件以其官方许可文本为准，本清单的分类仅作参考。

- 生成日期：2026-11-30
- 生成方式：本机依赖缓存 / 安装目录的许可文件关键词扫描（ripgrep）整理而成：
  - **Go**：`server/go.mod` 的 require 全集（直接 + 间接，共 65 个模块），逐模块在 Go 模块缓存（`go env GOMODCACHE`）对应目录内定位 `LICENSE*` / `COPYING*` / `NOTICE*` 文件并按文本关键词归类；
  - **网页**：扫描 `web/node_modules/.pnpm` 下各已安装包的 `LICENSE*` 文件（**包含开发依赖**，本版未能按生产依赖过滤）；
  - **安卓**：`mobile/android/gradle/libs.versions.toml` 的全部坐标，在 Gradle 缓存（`~/.gradle/caches/modules-2/files-2.1`）中查各构件 POM 的 `<licenses>` 段；
  - **镜像**：人工核对 `deploy/` 下三个 compose 文件的 `image` 字段。
- 复核命令（发布前建议重跑一次）：

  ```bash
  cd server && go list -m all                          # 后端模块全集
  cd web/client && pnpm licenses list --prod --json    # 网页生产依赖许可清单
  ```

---

## 一、后端（Go，server/go.mod，共 65 个模块）

### MIT（37 个）

- github.com/cespare/xxhash/v2 v2.3.0
- github.com/dustin/go-humanize v1.0.1
- github.com/gabriel-vasile/mimetype v1.4.16
- github.com/gin-contrib/sse v1.1.0
- github.com/gin-gonic/gin v1.12.0
- github.com/go-playground/locales v0.14.2
- github.com/go-playground/universal-translator v0.18.2
- github.com/go-playground/validator/v10 v10.30.6
- github.com/goccy/go-json v0.10.5
- github.com/goccy/go-yaml v1.19.2
- github.com/golang-jwt/jwt/v5 v5.3.1
- github.com/golang-migrate/migrate/v4 v4.20.1
- github.com/jackc/pgpassfile v1.0.0
- github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761
- github.com/jackc/pgx/v5 v5.13.0
- github.com/jackc/puddle/v2 v2.2.3
- github.com/jinzhu/inflection v1.0.0
- github.com/jinzhu/now v1.1.5
- github.com/json-iterator/go v1.1.12
- github.com/klauspost/cpuid/v2 v2.4.0
- github.com/leodido/go-urn v1.5.0
- github.com/lib/pq v1.10.9
- github.com/mattn/go-colorable v0.1.15
- github.com/mattn/go-isatty v0.0.22
- github.com/pelletier/go-toml/v2 v2.4.3
- github.com/philhofer/fwd v1.2.0
- github.com/quic-go/qpack v0.6.0
- github.com/quic-go/quic-go v0.59.0
- github.com/rs/xid v1.6.0
- github.com/rs/zerolog v1.35.1
- github.com/tinylib/msgp v1.6.4
- github.com/ugorji/go/codec v1.3.1
- go.uber.org/atomic v1.12.0
- go.yaml.in/yaml/v3 v3.0.5
- gopkg.in/yaml.v3 v3.0.1
- gorm.io/driver/postgres v1.6.3
- gorm.io/gorm v1.31.2

注：tinylib/msgp 与 philhofer/fwd 的 MIT 文本含「Portions Copyright (c) 2009 The Go Authors」归属行；go.yaml.in/yaml/v3 与 gopkg.in/yaml.v3 另附 Apache-2.0 的 NOTICE 文件（许可主体为 MIT）。

### Apache-2.0（12 个）

- github.com/bytedance/gopkg v0.1.3
- github.com/bytedance/sonic v1.15.0
- github.com/bytedance/sonic/loader v0.5.0
- github.com/cloudwego/base64x v0.1.6
- github.com/klauspost/compress v1.19.2
- github.com/minio/crc64nvme v1.1.1
- github.com/minio/md5-simd v1.1.2
- github.com/minio/minio-go/v7 v7.4.1
- github.com/modern-go/concurrent v0.0.0-20180306012644-bacd9c7ef1dd
- github.com/modern-go/reflect2 v1.0.2
- go.mongodb.org/mongo-driver/v2 v2.5.0
- gopkg.in/ini.v1 v1.67.3

注：klauspost/compress 主许可为 Apache-2.0，其仓库内 vendored 子目录（s2、snappy、internal/lz4ref、internal/snapref 等）另带 BSD/MIT 第三方许可文本，随上游原样分发。

### BSD-3-Clause（12 个）

- github.com/google/uuid v1.6.0
- github.com/klauspost/crc32 v1.3.0
- github.com/ledongthuc/pdf v0.0.0-20261125152515-e8918f005efa
- github.com/twitchyliquid64/golang-asm v0.15.1
- golang.org/x/arch v0.22.0
- golang.org/x/crypto v0.59.0
- golang.org/x/net v0.62.0
- golang.org/x/sync v0.25.0
- golang.org/x/sys v0.50.0
- golang.org/x/text v0.44.0
- golang.org/x/time v0.16.0
- google.golang.org/protobuf v1.36.12

### BSD-2-Clause（3 个）

- github.com/rabbitmq/amqp091-go v1.17.0
- github.com/redis/go-redis/v9 v9.24.0
- github.com/zeebo/xxh3 v1.1.0

### ISC（1 个）

- github.com/coder/websocket v1.8.15

### 弱传染 / 强传染 / 未识别（Go）

- 弱传染（MPL / LGPL / EPL）：**无**
- 强传染（GPL / AGPL / SSPL / BUSL 等）：**无**
- 未识别：**无**（65 个模块全部按包内许可文件归类）

---

## 二、网页（web/client）

扫描覆盖 `web/node_modules/.pnpm` 下全部已安装包（**含开发工具链**，如 eslint、vite、vitest、typescript 等；生产 / 开发过滤请用上面的复核命令）。绝大多数包的许可文件为标准 MIT 文本（超过 500 个，不再逐一罗列），其余分组如下。

### 直接生产依赖（package.json dependencies，共 22 项）

| 包 | 版本 | 许可 |
| --- | --- | --- |
| @agentmate/design-tokens | workspace:* | 本仓库自有包，随本仓库 LICENSE |
| @number-flow/vue | ^0.5.2 | MIT ※ |
| @tanstack/vue-query | ^5.66.0 | MIT ※ |
| @tanstack/vue-virtual | ^3.13.0 | MIT ※ |
| @vueuse/core | ^13.3.0 | MIT ※ |
| class-variance-authority | ^0.7.1 | Apache-2.0（已按包内 LICENSE 核验） |
| clsx | ^2.1.1 | MIT ※ |
| dompurify | ^3.2.4 | Apache-2.0 OR MPL-2.0（包内同时附 LICENSE 与 LICENSE-MPL，已核验） |
| echarts | ^5.6.0 | Apache-2.0（已核验） |
| katex | ^0.19.1 | MIT（已核验） |
| markdown-it | ^14.1.0 | MIT ※ |
| mermaid | ^12.3.0 | MIT（已核验） |
| motion-v | ^1.7.0 | MIT ※ |
| openapi-fetch | ^0.14.0 | MIT ※ |
| pinia | ^3.0.2 | MIT ※ |
| reka-ui | ^2.2.0 | MIT ※ |
| shiki | ^3.0.0 | MIT ※ |
| vue | ^3.5.13 | MIT ※ |
| vue-command-palette | ^0.2.3 | MIT ※ |
| vue-echarts | ^7.0.3 | MIT ※ |
| vue-i18n | ^11.1.2 | MIT ※ |
| vue-router | ^4.5.0 | MIT ※ |
| vue-sonner | ^2.0.7 | MIT ※ |

※ 标「※」者按各包 npm 声明与包内许可文件惯例归类为本版未逐包人工核验项，发布前请用 `pnpm licenses list --prod --json` 复核。

### Apache-2.0 组（许可文件以 Apache-2.0 文本为主，33 项）

@d3/d3-scale-chromatic（见注）、@swc/helpers@0.5.24、@trickfilm400/rollup-plugin-off-main-thread@3.0.0-pre1、@internationalized/date@3.12.4、@internationalized/number@3.6.9、echarts@5.6.0（另见下组）、fuse.js@6.6.2、expect-type@1.4.0、xml-name-validator@5.0.0、eslint-visitor-keys@3.4.3 / 4.2.1 / 5.0.1、@chevrotain/cst-dts-gen@13.2.0、@chevrotain/gast@13.2.0、@chevrotain/regexp-to-ast@13.2.0、@chevrotain/types@13.2.0、@chevrotain/utils@13.2.0、chevrotain@13.2.0、dompurify@3.5.0（另见下组）、ejs@3.1.10、class-variance-authority@0.7.1、typescript@5.8.3、@eslint/config-array@0.21.2、@eslint/config-helpers@0.4.2、@eslint/core@0.17.0、@eslint/object-schema@2.1.7、@eslint/plugin-kit@0.4.1、@humanfs/core@0.19.2、@humanfs/node@0.16.8、@humanwhocodes/module-importer@1.0.1、@humanwhocodes/retry@0.4.3、baseline-browser-mapping@2.11.39、detect-libc@2.1.2

注：d3-scale-chromatic 版本 3.1.1；以上以扫描到的包内 LICENSE 文本为准，个别包（如 echarts、dompurify）的许可文件同时含其它许可段落，见下组。

### 许可文件含其它许可关键字或多重文本的包（39 项）

以下包的 LICENSE 文件中出现 ISC / BSD / EPL / MPL / CC-BY / GPL 等关键字或多段文本，本版未逐包人工核验，归类请以各包 package.json 的 `license` 字段为准：

- **elkjs@0.12.2** —— **EPL-2.0 OR GPL-3.0-or-later 双许可；本项目按 EPL-2.0 使用**（mermaid 的传递依赖，用于流程图布局）
- **dompurify@3.5.0** —— Apache-2.0 OR MPL-2.0 双许可（包内同时附 LICENSE 与 LICENSE-MPL）
- robust-predicates@3.0.3、delaunator@5.1.0、at-least-node@1.0.0、idb@7.1.1、speakingurl@14.0.1、flatted@3.4.4、zrender@5.6.1、argparse@2.0.1、glob-parent@6.0.2、espree@10.4.0、espree@11.2.0、caniuse-lite@1.0.30001828、minimatch@3.1.5、minimatch@5.1.9、minimatch@9.0.9、lru-cache@5.1.1、lru-cache@10.4.3、foreground-child@3.3.1、webidl-conversions@7.0.0、abbrev@5.0.0、@ungap/structured-clone@1.4.0、signal-exit@4.1.0、ini@1.3.8、isexe@2.0.0、nopt@10.0.1、proto-list@1.2.4、semver@6.3.2、semver@7.8.6、which@2.0.2、yallist@3.1.1、rollup@4.68.8、lightningcss@1.33.0、lightningcss-win32-x64-msvc@1.33.0、picocolors@1.1.1、vite@6.4.6（包声明 MIT，许可文件含多段第三方文本）、vitest@3.2.7（包声明 MIT，许可文件含多段第三方文本）、echarts@5.6.0（另见 Apache 组）、dompurify@3.5.0（另见上）

### 弱传染 / 强传染 / 未识别（网页）

- 弱传染（EPL）：**elkjs@0.12.2**——EPL-2.0 OR GPL-3.0-or-later，**本项目按 EPL-2.0 使用**（EPL 为弱传染许可，再分发时需保留其许可与声明义务）
- 弱传染（MPL，可选）：**dompurify**——Apache-2.0 OR MPL-2.0，本项目按 Apache-2.0 使用（选择 Apache 选项则无传染义务）
- 强传染（GPL / AGPL 等）：**未发现**（GPL 仅作为 elkjs 双许可的可选项出现，本项目选择 EPL-2.0）
- 未识别：**khroma**——包内未附许可文件；其上游仓库声明为 MIT，发布前请确认最终安装版本

---

## 三、安卓（mobile/android/gradle/libs.versions.toml）

以下归类依据各构件在 Gradle 缓存中 POM 文件的 `<licenses>` 段。

### Apache-2.0（POM 声明）

- androidx.core:core-ktx 1.17.0
- androidx.core:core-splashscreen 1.2.0
- androidx.activity:activity-compose 1.11.0
- androidx.lifecycle:lifecycle-runtime-ktx / lifecycle-viewmodel-compose / lifecycle-runtime-compose 2.10.0
- androidx.navigation:navigation-compose 2.9.6
- androidx.compose:compose-bom 2025.10.01
- androidx.compose.ui:ui / ui-graphics / ui-tooling / ui-tooling-preview（版本随 BOM）
- androidx.compose.material3:material3 / material3-window-size-class（版本随 BOM）
- androidx.compose.material:material-icons-extended 1.7.8
- androidx.datastore:datastore-preferences 1.1.7
- androidx.room:room-runtime / room-ktx / room-compiler 2.8.2
- androidx.security:security-crypto 1.1.0
- androidx.exifinterface:exifinterface 1.4.1
- androidx.work:work-runtime-ktx 2.10.1
- androidx.media3:media3-exoplayer / media3-ui 1.8.0
- androidx.glance:glance-appwidget / glance-material 1.2.0
- androidx.hilt:hilt-navigation-compose / hilt-work / hilt-compiler 1.3.0
- com.google.dagger:hilt-android / hilt-android-compiler 2.57.2
- org.jetbrains.kotlinx:kotlinx-serialization-json 1.9.0
- org.jetbrains.kotlinx:kotlinx-coroutines-android / kotlinx-coroutines-test 1.10.2
- io.coil-kt:coil-compose 2.7.0
- com.squareup.retrofit2:retrofit / converter-kotlinx-serialization 3.0.0
- com.squareup.okhttp3:okhttp / logging-interceptor / okhttp-sse / mockwebserver3 5.1.0
- org.jetbrains.kotlin:kotlin-stdlib 2.2.21（传递依赖）
- 构建工具链（Gradle 插件）：com.android.tools.build:gradle 8.13.2、org.jetbrains.kotlin:kotlin-gradle-plugin 2.2.21、com.google.devtools.ksp:symbol-processing 及 com.google.devtools.ksp.gradle.plugin 2.2.21-2.0.5

### BSD-3-Clause（POM 声明，传递依赖）

- androidx.datastore:datastore-preferences-external-protobuf 1.1.7
- androidx.glance:glance-appwidget-external-protobuf 1.2.0

（两者为 Google Protocol Buffers 运行时，随 androidx 构件以传递依赖引入。）

### EPL-1.0（POM 声明，仅测试用）

- junit:junit 4.13.2

### 弱传染 / 强传染 / 未识别（安卓）

- 弱传染（EPL）：junit:junit 4.13.2（仅单元测试引入，不进入产物）
- 强传染（GPL / LGPL / AGPL）：**无**。历史说明：`ru.noties:jlatexmath-android 0.2.0` 的 POM 声明为 GPL-2.0（强传染），与本仓库 LICENSE 不相容，已于 2026-11-30 整体移除并替换为内置的 KaTeX（MIT）；现有 42 个依赖坐标的 POM 全量扫描无 GPL / AGPL / LGPL 命中。
- 未识别：无

### 内置到应用包里的第三方资源（assets）

| 资源 | 位置 | 许可 |
| --- | --- | --- |
| KaTeX 0.19.1（`katex.min.js`、`katex.min.css`、40 个 woff2 / woff 字体） | `mobile/android/app/src/main/assets/katex/` | 代码与样式表：MIT（随包附带 LICENSE 原文）；字体：SIL Open Font License 1.1——依据 KaTeX 上游仓库的公开声明，npm 分发包内未附独立的字体许可文件，说明见同目录 `FONTS-LICENSE.md` |
| Mermaid（`mermaid.min.js`） | `mobile/android/app/src/main/assets/mermaid/` | MIT（随包附带 LICENSE 原文） |

以上资源在应用内通过 WebView 仅从本地 assets 离线加载，不访问网络。

---

## 四、部署镜像（deploy/，独立运行的服务，不随本仓库分发）

| 镜像 | 引用位置 | 许可 |
| --- | --- | --- |
| pgvector/pgvector:pg16 | deploy/devdeps.compose.yml、deploy/middleware.compose.yml、deploy/compose/docker-compose.yml | PostgreSQL License（PostgreSQL 16 与 pgvector 扩展均适用） |
| redis:7-alpine | 同上三个文件 | 7.2 及之前为 BSD-3-Clause；7.4 起改为 RSALv2 / SSPLv1 双许可。`redis:7` 为浮动标签，以实际拉取版本的许可为准 |
| rabbitmq:3-management-alpine | 同上三个文件 | RabbitMQ 服务器为 MPL-2.0（弱传染）；镜像内其他捆绑组件以其各自许可为准 |
| bitnamilegacy/minio@sha256:451fe685…（digest 固定） | deploy/devdeps.compose.yml（minio 与 minio-init）、deploy/compose/docker-compose.yml | MinIO 服务本体为 **AGPL-3.0（强传染）**；Bitnami 镜像打包层另有其自身条款 |
| agentmate/minio:local（由上述镜像导入，`pull_policy: never`） | deploy/middleware.compose.yml | 同上，AGPL-3.0 |
| nginx:1.27-alpine | deploy/compose/docker-compose.yml（gateway） | BSD-2-Clause 风格的 nginx 许可 |

说明：以上均为独立运行的服务容器（数据库、缓存、消息队列、对象存储、网关），**不随本仓库的软件一起再分发**；本仓库的编译产物不链接它们的代码，应用仅通过标准协议访问（PostgreSQL wire protocol、Redis 协议、AMQP、S3 API、HTTP 反向代理）。

注意：AGPL-3.0 的义务不以「独立进程」自动豁免——若你对外提供依赖该 MinIO 实例的网络服务，仍需自行履行 AGPL-3.0 的相应义务（或向 MinIO 购买商业授权）。

---

## 发布前需要处理的关注项汇总

1. **elkjs**——按 EPL-2.0 使用双许可（弱传染），再分发时保留 EPL 声明义务。
2. **dompurify**——按 Apache-2.0 选项使用双许可，规避 MPL 义务。
3. **网页 MIT 组超过 500 个未逐项罗列**——发布前用 `pnpm licenses list --prod --json` 复核一遍生产依赖。
4. **redis:7 浮动标签**——许可随版本（7.2 前后）不同，建议改钉具体小版本标签。

---

更新记录：2026-11-30——安卓公式渲染库由声明为 GPL-2.0 的 `jlatexmath-android` 替换为内置 KaTeX（MIT），安卓依赖中不再有强传染许可的组件。
