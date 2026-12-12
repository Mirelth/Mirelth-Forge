# 媒体与理解工具

媒体工具默认**不注册**，只有设置 `FORGE_MEDIA_API_KEY` 后才会出现；`image_reverse_search`
额外要求 `BING_VISUAL_SEARCH_KEY`。它们都是外部付费调用并走审批，输出按 SHA-256
内容寻址保存到 `~/.forge/media/<kind>/<sha[:2]>/<sha>.<ext>`（`0600`）。

| 工具 | 作用 | 主要配置 |
| --- | --- | --- |
| `generate_image` / `edit_image` | 文生图 / 基于工作区图片编辑 | `FORGE_MEDIA_MODEL`（默认 `gpt-image-1`） |
| `transcribe_audio` | Whisper 兼容转写 | `FORGE_MEDIA_AUDIO_MODEL` |
| `text_to_speech` | OpenAI `/audio/speech` 合成语音 | `FORGE_MEDIA_SPEECH_MODEL` |
| `generate_video` | `/videos` 创建 + 轮询 + 下载 | `FORGE_MEDIA_VIDEO_MODEL` |
| `generate_music` | 音乐生成（默认 `/audio/music`） | `FORGE_MUSIC_ENDPOINT`、`FORGE_MEDIA_MUSIC_MODEL` |
| `images_understand` | 独立视觉模型描述图片 | `FORGE_MEDIA_VISION_MODEL` |
| `audios_understand` | 音频转写/总结 | `FORGE_MEDIA_AUDIO_UNDERSTAND_MODEL` |
| `videos_understand` | ffmpeg 抽帧 + 逐帧理解 | 本机 `ffmpeg` |
| `image_reverse_search` | Bing 视觉反搜 | `BING_VISUAL_SEARCH_KEY` |

```bash
export FORGE_MEDIA_API_KEY=sk-...
export FORGE_MEDIA_BASE_URL=https://api.openai.com/v1   # 可选
forge run "生成一张深色终端 UI 概念图并说明构图"
forge run "@screenshot.png 用 images_understand 找出界面里的报错"
```

约束与边界：

- 服务地址必须是 HTTPS（本机回环地址除外）；下载媒体有大小上限（图片 64 MB、音频 25 MB、视频/音乐 256 MB）。
- `image_reverse_search` 会把图片上传到 Bing；`--approval writes`（默认）下会先询问。
- `videos_understand` 需要本机安装 `ffmpeg`，未安装时返回明确错误。
- 视频生成为异步任务，单次工具调用最多等待 300 秒（可传 `timeout`，上限 600）。
- 媒体工具不会把二进制塞进模型上下文，只返回保存路径、大小与 SHA-256。
