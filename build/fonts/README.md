# 自定义字体目录

把要打包进镜像的字体文件（`.ttf` / `.otf` / `.ttc`）放到本目录。

构建 `Dockerfile.server` / `Dockerfile.mcp` 时会整体 COPY 到镜像的
`/usr/local/share/fonts/custom` 并执行 `fc-cache -f`，LibreOffice 与
fontconfig 即可识别使用。

常用 Windows 中文字体文件名参考（**仅限内部使用，勿对外分发**）：

| 字体 | 文件名 |
|------|--------|
| 仿宋 | `simfang.ttf` |
| 黑体 | `simhei.ttf` |
| 楷体 | `simkai.ttf` |
| 宋体 | `simsun.ttc` |
| 微软雅黑 | `msyh.ttc` |

注意：这些是微软版权字体，分发需自行确认授权。
