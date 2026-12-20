# Screenshots

Captured on 2026-12-20 from the Linux desktop build (version 0.7.0, `feat/agent-skills` branch), using a 1200 × 820 window (`1198 × 818` content area) and the light theme. Each README shows three views in its own language:

| View | English | Simplified Chinese |
| --- | --- | --- |
| Station browser and sidebar | `stations-light.png` | `stations-zh-CN.png` |
| Podcasts, offline playback, and live subtitle bar | `podcasts-light.png` | `podcasts-zh-CN.png` |
| Settings | `settings.png` | `settings-zh-CN.png` |

The capture ran against a fresh isolated XDG profile containing the public Radio Browser initial catalog plus synthetic sample podcast feeds, offline WAV audio, and sample timed transcripts—with no personal favorites, history, custom stations, or private URLs. Audio playback was muted. The images show the actual WebKitGTK application, not a mockup; window controls and fonts vary across platforms.

To refresh them, build the current app, launch with an isolated profile, choose the matching interface language in Settings, and capture only the app window. Use public stations and non-personal sample feeds, avoid private URLs and personal listening data, and update both READMEs if image names change. Station logos and broadcast metadata remain the property of their respective providers.
