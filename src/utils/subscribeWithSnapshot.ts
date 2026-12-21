// An event received after subscribing takes precedence over a pending startup read.
export function subscribeWithSnapshot<T>(
  event: { on: (listener: (value: T) => void) => () => void },
  read: () => Promise<T>,
  apply: (value: T) => void,
) {
  let pending = true;
  const off = event.on((value) => {
    pending = false;
    apply(value);
  });
  void read().then((value) => {
    if (pending) apply(value);
  }).catch(() => {});
  return () => {
    pending = false;
    off();
  };
}
