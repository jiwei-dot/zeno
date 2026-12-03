---
name: webapp-builder
description: Build and preview interactive web pages or small Python web apps inside the cloud computer's /workspace directory and verify them visually in Google Chrome. Use when the user asks to build a webpage, dashboard, game, or demo app.
---

# Web App Builder Skill

When building an interactive web page or web app in the cloud computer:

1. Write clean HTML/CSS/JS files into `/workspace/` using `mcp__cloud_computer__file_write` (or run a local Python HTTP server inside the cloud computer via `mcp__cloud_computer__bash_exec`).
2. Open the page in the cloud computer's Google Chrome using `mcp__cloud_computer__browser_open` (e.g. `file:///workspace/index.html` or `http://127.0.0.1:<port>`).
3. Capture a screenshot via `mcp__cloud_computer__browser_screenshot` and inspect the rendered layout to confirm there are no visual glitches or console/render issues before reporting completion.
