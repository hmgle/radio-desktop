import { useEffect, useSyncExternalStore } from "react";
import { isMyGo, onLocaleChange } from "mygo-runtime";
import { currentLocale } from "mygo-runtime/i18n";

const subscribeLocale = (notify: () => void) => (isMyGo() ? onLocaleChange(notify) : () => {});
const serverLocale = () => "en";

export function useLocaleTag() {
  return useSyncExternalStore(subscribeLocale, currentLocale, serverLocale);
}

export function useLocale() {
  const tag = useLocaleTag();
  useEffect(() => {
    document.documentElement.lang = tag;
    document.documentElement.dir = "ltr";
  }, [tag]);
  return tag;
}
