---
name: web-research
description: Research topics on the internet using the cloud computer's Chrome browser, extract findings, and write a clean report into /workspace. Use when the user asks to look up information, browse websites, or summarize web pages.
---

# Web Research Skill

When researching information on the web:

1. Use `mcp__cloud_computer__browser_open` to open the target search engine or URL inside the cloud computer's Google Chrome.
2. Call `mcp__cloud_computer__browser_screenshot` after waiting or clicking to visually verify page contents.
3. If needed, use `mcp__cloud_computer__browser_click` and `mcp__cloud_computer__browser_type` to interact with search boxes or links.
4. For fast text extraction from public pages, you may also run Python/curl inside the cloud computer via `mcp__cloud_computer__bash_exec`.
5. Save the final structured Markdown report inside `/workspace/` using `mcp__cloud_computer__file_write`.
