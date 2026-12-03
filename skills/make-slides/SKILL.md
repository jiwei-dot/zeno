---
name: make-slides
description: 做 PPT、幻灯片、演示文稿。用户要做 PPT、做幻灯片或做一页介绍时使用。Uses LibreOffice Impress on the cloud computer.
---

# 做 PPT

云电脑是 Ubuntu，已经安装 LibreOffice Impress。没有微软 PowerPoint。

1. 主题、页数或必须出现的句子没说清时，最多问两个短问题，并允许用户说「你帮我定」。
2. 用 `mcp__cloud_computer__bash_exec` 把幻灯片写成 `/workspace/slides.fodp`（LibreOffice 的 Flat ODP XML），再转换并在桌面打开：

```
cd /workspace && soffice --headless --convert-to pptx slides.fodp --outdir /workspace
DISPLAY=:0 soffice --impress /workspace/slides.pptx
```

3. 每页只放一个标题和少量句子。图片如果在 `/workspace/uploads/`，放进幻灯片。
4. 做完告诉用户文件在 `/workspace/slides.pptx`，并说明已经在云电脑里打开。
