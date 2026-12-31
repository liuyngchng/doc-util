# doc-util API 文档

## 概述

HTTP 服务，接收 PDF / DOCX / .doc 文件，返回转换结果。提供五种能力：

| 端点 | 模式 | 产出 | 输入格式 |
|------|------|------|----------|
| `/convert/image` | 截图版 | `.docx` | PDF |
| `/convert/image/legacy` | 截图版（WPS 兼容） | `.docx` | PDF |
| `/convert/text` | 文字版 | `.text.docx` | PDF |
| `/convert/doc` | .doc 转换 | `.docx` | .doc (OLE2) |
| `/convert/pdf` | 转 PDF | `.pdf` | .docx (OOXML) / .doc (OLE2) |
| `/extract/txt` | 纯文本 | JSON | PDF / DOCX / .doc |
| `/cache/clear` | 清理缓存 | JSON | — |

---

## 端点

### 1. 健康检查

```
GET /health
```

**响应**

```
200 OK
Content-Type: application/json

{"status":"ok"}
```

---

### 2. 截图版转换

```
POST /convert/image
Content-Type: multipart/form-data
```

每页渲染为 JPEG 图片嵌入 DOCX，适合所有 PDF（包括纯扫描件）。支持对指定的热词（hotwords）自动标注红色下划线。

**请求**

| 字段 | 类型 | 必填 | 说明 |
|------|------|------|------|
| `file` | file | 是 | 要转换的 PDF 文件（仅接受 `%PDF` magic bytes），最大 64 MB |
| `hotwords` | string | 否 | 要标注的热词列表，多个热词用逗号、分号或换行分隔（大小写不敏感） |

**成功响应**

```
200 OK
Content-Type: application/vnd.openxmlformats-officedocument.wordprocessingml.document
Content-Disposition: attachment; filename="xxx.docx"

<DOCX 二进制流>
```

#### 热词标注（hotwords）

当传入 `hotwords` 参数时，截图版转换会在输出 DOCX 的每一页图片上，自动搜索这些关键词，并在匹配位置绘制**红色下划线**。

**PDF 文件**：
- **有文字层**：直接利用 PDF 内嵌文字的空间坐标定位，速度快、位置精确
- **无文字层（扫描件）**：自动运行 OCR 识别文字并获取文本框坐标来定位，需要 OCR 模型

**热词分隔格式示例**：

```
# 逗号分隔
hotwords=关键词1,关键词2,关键词3

# 分号分隔
hotwords=关键词1;关键词2

# 混合分隔
hotwords=关键词1,关键词2;关键词3
```

**注意事项**：
- 匹配是大小写不敏感的（`Hello` 和 `hello` 等效）
- 中文热词支持良好
- 热词跨 span / 跨行时可能无法完整匹配，建议热词不要太长
- 标注是在渲染后的图片上直接画线，不会修改 DOCX 的文字层

---

### 3. 截图版转换（WPS 兼容）

```
POST /convert/image/legacy
Content-Type: multipart/form-data
```

与 `/convert/image` 行为一致（每页渲染为 JPEG 图片嵌入 DOCX、支持 hotwords 热词标注），区别在于**分页方式**：legacy 接口用 `<w:pageBreakBefore/>` 段落属性分页，而不是「空段落 + `<w:br w:type="page"/>`」。

**适用场景**：客户/旧版 WPS 打开 `/convert/image` 产出的文档时，会在两页图片之间多出空白页（旧 WPS 不会折叠承载分页符的空段落）。legacy 接口消除了空段落，避免该问题。

> 其余请求、响应、热词、错误码均与 `/convert/image` 相同，请参照上文第 2 节。

---

### 4. 文字版转换

```
POST /convert/text
Content-Type: multipart/form-data
```

优先使用 MuPDF 提取 PDF 内嵌文字层；对纯扫描件（无文字层）回退到 OCR 识别。

**请求**

| 字段 | 类型 | 必填 | 说明 |
|------|------|------|------|
| `file` | file | 是 | 要转换的 PDF 文件（仅接受 `%PDF` magic bytes），最大 64 MB |

**成功响应**

```
200 OK
Content-Type: application/vnd.openxmlformats-officedocument.wordprocessingml.document
Content-Disposition: attachment; filename="xxx.text.docx"

<DOCX 二进制流>
```

---

### 5. .doc 转 .docx

```
POST /convert/doc
Content-Type: multipart/form-data
```

接收旧版 Word `.doc`（OLE2 Compound Document）文件，通过 LibreOffice headless 转换为 `.docx` 并返回。

**请求**

| 字段 | 类型 | 必填 | 说明 |
|------|------|------|------|
| `file` | file | 是 | 要转换的 `.doc` 文件（仅接受 OLE2 magic bytes `D0 CF 11 E0`），最大 64 MB |

**成功响应**

```
200 OK
Content-Type: application/vnd.openxmlformats-officedocument.wordprocessingml.document
Content-Disposition: attachment; filename="xxx.docx"

<DOCX 二进制流>
```

**说明**：
- 依赖 `libreoffice-writer-nogui`（Docker server 镜像已内置）；LibreOffice 未安装时返回 500。
- 单次转换超时 60 秒。
- 非 OLE2 文件（如 PDF、DOCX）返回 400。

---

### 6. Word / .doc 转 PDF

```
POST /convert/pdf
Content-Type: multipart/form-data
```

接收 `.docx`（OOXML）或旧版 `.doc`（OLE2）文件，通过 LibreOffice headless 转换为 PDF 并返回。

**类型检测说明**：文件类型根据 **magic bytes** 自动识别，不依赖文件名后缀：

| magic bytes | 文件类型 | 说明 |
|-------------|----------|------|
| `PK` ZIP + `word/document.xml` | .docx (OOXML) | 打开 ZIP 包校验存在 word/document.xml |
| `D0 CF 11 E0 A1 B1 1A E1` | .doc (OLE2) | OLE2 Compound Document |

因此即使文件名与实际内容不符（如 `.doc` 实为 docx、`.docx` 实为 doc），也能正确转换。非 docx/doc 文件（如 PDF）返回 400。

**请求**

| 字段 | 类型 | 必填 | 说明 |
|------|------|------|------|
| `file` | file | 是 | 要转换的 `.docx` 或 `.doc` 文件，最大 64 MB |

**成功响应**

```
200 OK
Content-Type: application/pdf
Content-Disposition: inline; filename="xxx.pdf"

<PDF 二进制流>
```

**说明**：
- 依赖 `libreoffice-writer-nogui`（Docker server 镜像已内置）；LibreOffice 未安装时返回 500。
- 单次转换超时 60 秒。
- 非 docx/doc 文件（如 PDF、图片等）返回 400。
- 结果会按文件内容 SHA-256 缓存（见[缓存行为](#缓存行为)）。

---

### 7. 纯文本提取

```
POST /extract/txt
Content-Type: multipart/form-data
```

接收 PDF、DOCX、旧版 Word `.doc` 或独立图片文件，返回其中全部文本及 OCR 置信度（JSON）。文件类型根据 magic bytes 自动识别，不依赖文件名。图片中的文字会通过 OCR 提取。

#### 输入格式支持

| 格式 | 扩展名 | 检测方式 | 说明 |
|------|--------|----------|------|
| PDF | `.pdf` | `%PDF` magic | MuPDF 文字层提取 + 扫描页 OCR 渲染 |
| DOCX | `.docx` | `PK` ZIP magic + `word/document.xml` | 解析正文文本 + 内嵌图片 OCR |
| .doc | `.doc` | OLE2 Compound Document magic (`D0 CF 11 E0`) | LibreOffice headless → DOCX → 提取文本 |
| 图片 | `.png` `.jpg` `.jpeg` `.bmp` `.gif` `.tiff` `.tif` `.webp` | `image.DecodeConfig` 可解码 | 整图 OCR + 印章检测 |

其他格式（如 `.odt`、`.xls` 等）不会被识别，直接走 PDF 分支，MuPDF 打开失败返回错误。

**请求**

| 字段 | 类型 | 必填 | 说明 |
|------|------|------|------|
| `file` | file | 是 | 要提取的 PDF / DOCX / .doc / 图片文件，最大 64 MB |

**成功响应**

```
200 OK
Content-Type: application/json; charset=utf-8

{
  "text": "提取的纯文本内容...",
  "ocr_confidence": 0.95,
  "has_seal": true,
  "seal_text": ["北京XX科技有限公司", "财务专用章"]
}
```

| 字段 | 类型 | 说明 |
|------|------|------|
| `text` | string | 提取的全部文本（多页以换行分隔） |
| `ocr_confidence` | float64 | 文档级加权平均置信度，0.0–1.0 |
| `has_seal` | bool | 文档是否**检测到印章**（任意页面检测到印章框即为 true，与印章文字是否识别成功无关） |
| `seal_text` | []string | 印章区域 OCR 识别出的文字（已清洗去除识别 artifacts），包含中心横排文字和环形文字；需要部署 OCR 模型 |

#### 印章检测说明

印章识别分两步：先用 PP-OCRv4 印章**检测**模型（`models/seal_det/inference.onnx`）定位印章，再对印章内的文字做识别。

- **检测**：定位页面中的圆形/椭圆形印章区域。检测到印章即 `has_seal=true`，即使后续文字识别为空。
- **文字识别**（`seal_text`）：
  - **中心横排文字**（如「财务专用章」「综合管理部」）：两级检测——整页定位印章 → 裁剪 → 再检测文字段 → 逐段 OCR。
  - **环形文字**（沿圆弧排布的公司名，如「中国石油天然气集团有限公司」）：对印章做红色像素圆形拟合（Kasa 最小二乘法）得到圆心和半径，再极坐标展开（polar unwrap）成横排条，然后 OCR。展开时采用多个起点角度投票，默认 sweep 80% 避免绕回重复。
- **PDF**：所有页面都做印章检测（印章是图形元素，MuPDF 文字提取无法获取）。有文字层的页面也会渲染为图片来检测印章。
- **DOCX / .doc**：仅对内嵌图片做印章检测。
- **图片**：整图做印章检测。
- 若 OCR 模型或印章检测模型未部署，`seal_text` 返回空数组 `[]`、`has_seal` 为 `false`。

> **环形文字识别依赖红色印章**：环形文字提取基于「红色像素 → 圆形拟合 → 极坐标展开」的流程，因此**只对红色圆形印章有效**。蓝色/黑色印章、椭圆印章的环形文字识别效果会明显下降或不可用。中心横排文字不依赖颜色。

#### 置信度说明

- **1.0**：纯文本提取（PDF 文字层、DOCX 正文文本），无 OCR 参与。
- **0.0–1.0**：部分或全部内容来自 OCR，值越低说明识别越不可靠。
- 计算方式：以每个字符数为权重，对各行置信度做加权平均。OCR 行的置信度为模型返回的行级置信度；原生文本行固定为 1.0。

#### 行为说明

- **PDF**：优先用 MuPDF 提取文字层；纯扫描页（无文字层）渲染为图片后 OCR。**所有页面**（无论有无文字层）都会渲染为图片做印章检测。
- **DOCX**：解析正文文本，并对内嵌图片逐张 OCR，按文档顺序合并返回。
- **.doc**：先调用 LibreOffice headless（`soffice --headless --convert-to docx`）转为 DOCX，再按 DOCX 流程提取；单次转换超时 60s。需要 Docker 镜像安装 `libreoffice-writer-nogui`。
- **图片**：整张图片作为单页 OCR，同时做印章检测。

#### 已知限制

- **PDF 内嵌图片**：go-fitz 不暴露「提取页内嵌图片」的 API，因此「既有文字层又嵌了图片」的页面，只提取文字层，页内图片不会被单独 OCR；纯图片页（无文字层）会整页渲染后 OCR。
- **DOCX**：仅处理正文 `word/document.xml` 与 `word/media/` 内嵌图片，不含页眉、页脚、脚注、文本框；无法解码的图片格式（如 EMF/WMF）会被跳过。
- **.doc**：依赖 LibreOffice 转换质量，复杂排版（表格、多栏、嵌入对象）可能有差异。LibreOffice 未安装时返回 500 错误。
- **图片**：仅识别可解码的位图格式；SVG 等矢量格式需先转为位图。图片大小受上传限制（64 MB）。
- **印章检测**：仅检测圆形/椭圆形的印章区域，不判断印章类型（如「公章」「合同章」「财务章」）；检测到印章框即 `has_seal=true`，但 `seal_text` 可能为空（文字识别失败时）。环形文字识别依赖红色像素，红章在灰度/彩色渲染下对比度下降会影响识别精度；蓝色/黑色印章、椭圆印章的环形文字识别效果较差。

---

### 8. 清理缓存

```
DELETE /cache/clear
```

清空全部持久化缓存（所有桶的所有条目），并将缓存占用大小归零。无需请求体。

**成功响应**

```
200 OK
Content-Type: application/json

{"status":"cleared"}
```

**示例**

```bash
curl -X DELETE -k --noproxy "*" https://localhost:20002/cache/clear -w'\n'
```

---

### 错误响应

| 状态码 | 说明 |
|--------|------|
| 400 | 请求格式错误（缺少 file 字段、非 multipart、文件格式不支持等） |
| 413 | 文件超过 64 MB |
| 429 | 并发转换数超过上限（`MAX_CONCURRENT_CONVERSIONS`，默认 4） |
| 500 | 转换失败或内部错误 |

---

## 配置

| 环境变量 | 默认值 | 说明 |
|----------|--------|------|
| `PORT` | `20002` | 监听端口 |
| `LOG_LEVEL` | `info` | 日志级别：`debug` / `info` / `warn` / `error` |
| `LOG_DIR` | (空) | 日志输出目录（不设置则只写 stderr）。设置后写入 `server.log`，按天滚动，前一天日志 gzip 压缩为 `server.log.<日期>.gz` |
| `MAX_CONCURRENT_CONVERSIONS` | `4` | 并发转换上限（超限返回 429） |
| `TLS_CERT_FILE` | (空) | TLS 证书路径（与 `TLS_KEY_FILE` 同时设置时启用 HTTPS） |
| `TLS_KEY_FILE` | (空) | TLS 私钥路径 |
| `CACHE_DB` | `cache.db` | 缓存数据库路径（bbolt 单文件，相对路径按二进制所在目录解析） |
| `CACHE_TTL_HOURS` | `168` | 缓存条目有效期（小时），超过即视为未命中并删除 |
| `CACHE_MAX_MB` | `2048` | 缓存总容量上限（MB），超限按最旧条目淘汰 |

## 缓存行为

五个转换/提取接口（`/convert/image`、`/convert/image/legacy`、`/convert/text`、`/convert/doc`、`/convert/pdf`、`/extract/txt`）都会对结果做持久化缓存，命中后直接返回，不再重新渲染 / OCR / 调用 LibreOffice。

- **缓存键**：基于上传文件的 **SHA-256 内容哈希**。文件名不同但内容相同会命中同一缓存；内容不同但文件名相同则各自独立。
- **接口隔离**：六个接口使用独立的缓存桶（bucket），同一文件在 `/convert/image` 与 `/convert/text` 的缓存互不干扰。`/convert/image` 与 `/convert/image/legacy` 也各自独立（分页方式不同，产物字节不同）。
- **热词参与**：`/convert/image` 与 `/convert/image/legacy` 的缓存键会额外纳入规范化后的热词集合（排序 + 小写 + 去重），因此相同文件 + 相同热词命中，热词不同则各自缓存。
- **过期与淘汰**：缓存条目有效期 `CACHE_TTL_HOURS`（默认 168 小时 = 7 天）；总容量超过 `CACHE_MAX_MB`（默认 2 GiB）时，按最旧条目优先淘汰。
- **存储**：使用 [bbolt](https://github.com/etcd-io/bbolt) 单文件数据库（`CACHE_DB`），持久化在进程重启之间保留。Docker 部署时挂载到 `/app/cache`。


## 示例

### 健康检查

```bash
curl -s -k --noproxy "*" https://localhost:20002/health -w'\n'
```

### 截图版转换

```bash
curl -X POST -k --noproxy "*" https://localhost:20002/convert/image \
  -F "file=@input.pdf" \
  -o output.docx -w'\n'
```

### 截图版转换（WPS 兼容）

```bash
curl -X POST -k --noproxy "*" https://localhost:20002/convert/image/legacy \
  -F "file=@input.pdf" \
  -o output.docx -w'\n'
```

### 截图版转换（带热词标注）

```bash
curl -X POST -k --noproxy "*" https://localhost:20002/convert/image \
  -F "file=@input.pdf" \
  -F "hotwords=关键词1,关键词2,关键词3" \
  -o output.docx -w'\n'
```

### 文字版转换

```bash
curl -X POST -k --noproxy "*" https://localhost:20002/convert/text \
  -F "file=@input.pdf" \
  -o output.text.docx -w'\n'
```

### .doc 转换

```bash
# 将旧版 .doc 转为 .docx
curl -X POST -k --noproxy "*" https://localhost:20002/convert/doc \
  -F "file=@document.doc" \
  -o output.docx -w'\n'
```

### Word / .doc 转 PDF

```bash
# .docx 转 PDF
curl -X POST -k --noproxy "*" https://localhost:20002/convert/pdf \
  -F "file=@document.docx" \
  -o output.pdf -w'\n'

# .doc 转 PDF（旧版 Word）
curl -X POST -k --noproxy "*" https://localhost:20002/convert/pdf \
  -F "file=@document.doc" \
  -o output.pdf -w'\n'
```

### 纯文本提取

```bash
# PDF
curl -X POST -k --noproxy "*" https://localhost:20002/extract/txt \
  -F "file=@input.pdf" -w'\n'

# DOCX
curl -X POST -k --noproxy "*" https://localhost:20002/extract/txt \
  -F "file=@input.docx" -w'\n'

# .doc（旧版 Word）
curl -X POST -k --noproxy "*" https://localhost:20002/extract/txt \
  -F "file=@document.doc" -w'\n'
```

### 显示上传进度

```bash
curl -X POST -k https://localhost:20002/convert/image \
  -F "file=@input.pdf" \
  -o output.docx \
  --progress-bar -w'\n'
```

### 验证结果

```bash
# 检查返回的文件类型（DOCX 本质是 ZIP）
file output.docx
# 输出: output.docx: Microsoft Word 2007+
```

## 限制

- 上传文件最大 64 MB
- 不支持加密 PDF
- 读写超时：请求 60 秒，响应 300 秒
- 并发转换上限默认 4（可通过 `MAX_CONCURRENT_CONVERSIONS` 调整）