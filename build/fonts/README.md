# 自定义字体目录

把要打包进镜像的字体文件（`.ttf` / `.otf` / `.ttc`）以 **gzip 压缩形式**（`.gz`）
放到本目录。构建 `Dockerfile.server` / `Dockerfile.mcp` 时会把本目录整体 COPY
到镜像的 `/usr/local/share/fonts/custom`，构建期 `gunzip` 解压后执行
`fc-cache -f`，LibreOffice 与 fontconfig 即可识别使用。

> 为什么压缩：这些字体合计约 119MB，直接入库/进构建上下文体积大；gzip 后约
> 72MB。解压后的原始字体（`.ttf`/`.ttc`/`.otf`）已加入 `.gitignore`，勿入库。

当前已放入的字体（来自 Windows 系统，**仅限内部使用，勿对外分发**）：

| 字体 | 文件名 | 说明 |
|------|--------|------|
| 仿宋 | `simfang.ttf` | 公文正文常用 |
| 黑体 | `simhei.ttf` | 标题/强调常用 |
| 楷体 | `simkai.ttf` | 公文中常用 |
| 宋体 | `simsun.ttc` | 含宋体 + 新宋体 |
| 宋体扩展B | `simsunb.ttf` | GB18030 扩展字符 |
| 宋体扩展G | `SimsunExtG.ttf` | CJK 扩展 G |
| 微软雅黑 | `msyh.ttc` | 含微软雅黑 UI |
| 微软雅黑粗体 | `msyhbd.ttc` | |
| 微软雅黑细体 | `msyhl.ttc` | |

## 公文 GB2312 字体别名

老版公文文档常使用 `仿宋_GB2312`、`楷体_GB2312`、`黑体_GB2312`、`宋体_GB2312`
这类名称，它们在 Ubuntu / LibreOffice 默认环境中不存在。

fontconfig 别名配置 `build/fontconfig/65-gb2312-alias.conf` 会在构建时 COPY 到
`/etc/fonts/conf.d/`，将上述名称映射到本目录打包的微软字体。

| 文档里的名称 | 映射到 |
|-------------|--------|
| `仿宋_GB2312` / `FangSong_GB2312` | 仿宋 (simfang.ttf) |
| `楷体_GB2312` / `KaiTi_GB2312` | 楷体 (simkai.ttf) |
| `黑体_GB2312` / `SimHei_GB2312` | 黑体 (simhei.ttf) |
| `宋体_GB2312` / `SimSun_GB2312` | 宋体 (simsun.ttc) |

验证（进容器后）：
```bash
fc-match "仿宋_GB2312"    # 应输出 simfang.ttf
fc-match "楷体_GB2312"
fc-list | grep -iE 'fang|kai|仿宋|楷体'
```

## 版权注意

这些是微软版权字体，分发需自行确认授权。新增或删除字体后无需改
Dockerfile，直接重新构建镜像即可。
