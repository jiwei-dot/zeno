---
name: edit-sheet
description: 整理表格、按日期排序、算合计、改 csv 或 xlsx。用户要整理表格、排序、求和或改 Excel 时使用。Uses LibreOffice Calc on the cloud computer.
---

# 整理表格

云电脑是 Ubuntu，已经安装 LibreOffice Calc。没有微软 Excel。

1. 用户上传的表格在 `/workspace/uploads/`。先用 `mcp__cloud_computer__file_list` 和 `mcp__cloud_computer__file_read` 看清列名。
2. 排序依据或合计口径没说清时，最多问两个短问题，并允许用户说「你帮我定」。
3. csv 用 `mcp__cloud_computer__bash_exec` 里的 python3 排序并算合计，写出 `/workspace/sheet.csv`，再转成 xlsx：

```
cd /workspace && soffice --headless --convert-to xlsx sheet.csv --outdir /workspace
DISPLAY=:0 soffice --calc /workspace/sheet.xlsx
```

4. 已经是 xlsx 或 ods 时，用 python3 或 soffice 处理，结果仍写到 `/workspace/sheet.xlsx`，并用上面的命令在桌面打开。
5. 做完告诉用户结果路径，以及排序方式和合计数字。
