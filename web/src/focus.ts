/**
 * giveFocusBack returns the focus to the control that had it before a dialog opened. When that control
 * is gone, replaced by the action the dialog ran, the page's content takes it, so the next Tab starts
 * there and not at the top bar.
 */
export function giveFocusBack(opener: HTMLElement | null): void {
  if (opener?.isConnected === true && opener !== document.body) {
    opener.focus();
    return;
  }
  document.querySelector<HTMLElement>("main")?.focus({ preventScroll: true });
}
