import { currentLocale } from "mygo-runtime/i18n";

function isZh(): boolean {
  return currentLocale().toLowerCase().startsWith("zh");
}

export const overlayMessages = {
  podcastSubtitleLoadingModel: () => (isZh() ? "正在加载语音模型…" : "Loading speech model…"),
  podcastSubtitleGenerating: () => (isZh() ? "正在实时生成字幕" : "Generating live subtitles"),
  podcastSubtitleMissing: () => (isZh() ? "该单集未提供时间轴字幕。" : "This episode has no timed feed subtitles."),
  podcastSubtitleWaitingSpeech: () => (isZh() ? "等待语音内容…" : "Listening for speech…"),
  desktopCaptionsPaused: () => (isZh() ? "已暂停" : "Paused"),
  desktopCaptions: () => (isZh() ? "桌面字幕" : "Desktop captions"),
  podcastSkipBack: (seconds: number) => (isZh() ? `后退 ${seconds} 秒` : `Back ${seconds}s`),
  podcastSkipForward: (seconds: number) => (isZh() ? `前进 ${seconds} 秒` : `Forward ${seconds}s`),
  pause: () => (isZh() ? "暂停" : "Pause"),
  play: () => (isZh() ? "播放" : "Play"),
  desktopCaptionsPrevCue: () => (isZh() ? "上一句" : "Previous line"),
  desktopCaptionsNextCue: () => (isZh() ? "下一句" : "Next line"),
  desktopCaptionsOpacity: () => (isZh() ? "悬浮字幕透明度" : "Overlay opacity"),
  desktopCaptionsLock: () => (isZh() ? "锁定桌面字幕（鼠标穿透）" : "Lock desktop captions"),
  desktopCaptionsOpenMain: () => (isZh() ? "打开主窗口完整字幕" : "Open full transcript"),
  desktopCaptionsHide: () => (isZh() ? "隐藏桌面字幕" : "Hide desktop captions"),
  desktopCaptionsUnlock: () => (isZh() ? "解锁桌面字幕" : "Unlock desktop captions"),
} as const;
