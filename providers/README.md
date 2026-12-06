# providers/

运行时适配器目录。把 `examples/providers/*.js` 拷进来，或用 `EG_PROVIDERS_DIR` 指向别处。

- 文件变化会被监视并热加载（防抖 300 ms）。
- 加载失败的适配器保留上一可用版本，错误显示在后台「供应商」页。
- 不要放符号链接；适配器大小上限 256 KB。
