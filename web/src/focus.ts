/**
 * giveFocusBack returns the focus to the control that had it before a dialog opened. The dialog is
 * closed first, since the page behind a modal dialog cannot take the focus. When that control is
 * gone by the next frame, replaced by what the dialog did, or hidden in a menu that has folded, the
 * page's content takes the focus, so the next Tab starts there and not at the top bar.
 */
export function giveFocusBack(opener: HTMLElement | null, dialog?: HTMLDialogElement | null): void {
  if (dialog?.open === true) {
    dialog.close();
  }
  if (opener?.isConnected === true && opener !== document.body) {
    opener.focus();
  }
  requestAnimationFrame(() => {
    if (document.activeElement === document.body || document.activeElement === null) {
      document.querySelector<HTMLElement>("main")?.focus({ preventScroll: true });
    }
  });
}
