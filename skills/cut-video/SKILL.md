---
name: cut-video
description: 剪视频、裁掉一段、缩短成片、加字幕并导出。用户要剪视频、截取片段、加字幕或导出 mp4 时使用。Uses ffmpeg on the cloud computer.
---

# 剪视频

云电脑是 Ubuntu，已经安装 ffmpeg。没有剪映。

1. 用户上传的文件在 `/workspace/uploads/`。先用 `mcp__cloud_computer__file_list` 看有哪些视频。
2. 时长或字幕没说清时，最多问两个短问题，并允许用户说「你帮我定」。
3. 用 `mcp__cloud_computer__bash_exec` 调用 ffmpeg。成片写到 `/workspace/output.mp4`。
4. 字幕用同目录的 `.srt`，字体用已安装的 Noto CJK。例如裁到大约一分钟：`ffmpeg -y -i 输入文件 -t 60 -vf "subtitles=字幕.srt:force_style='FontName=Noto Sans CJK SC'" /workspace/output.mp4`。没有字幕文件就不要加 subtitles 滤镜。
5. 做完告诉用户成片路径和大概时长。桌面上看文件用 `DISPLAY=:0 thunar /workspace`。
