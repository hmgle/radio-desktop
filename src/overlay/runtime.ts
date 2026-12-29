import { bind, event } from "mygo-runtime";
import type { CaptionFrame, OverlayRect, OverlayStateEvent, Settings, SettingsPatch } from "../mygo";

export const OverlayService = {
  captionOverlayCommand: bind<[string, number], void>("Service.CaptionOverlayCommand", (cmd: string, arg: number) => [cmd, arg]),
  getCaptionOverlayFrame: bind<[], CaptionFrame>("Service.GetCaptionOverlayFrame", () => []),
  getCaptionOverlayState: bind<[], OverlayStateEvent>("Service.GetCaptionOverlayState", () => []),
  getSettings: bind<[], Settings>("Service.GetSettings", () => []),
  setCaptionOverlayInputRegion: bind<[OverlayRect], void>("Service.SetCaptionOverlayInputRegion", (rect: OverlayRect) => [rect]),
  updateSettings: bind<[SettingsPatch], Settings>("Service.UpdateSettings", (p: SettingsPatch) => [p]),
} as const;

export const overlayEvents = {
  captionFrame: event<CaptionFrame>("captionFrame"),
  overlayState: event<OverlayStateEvent>("overlayState"),
  settingsChanged: event<Settings>("settingsChanged"),
} as const;
