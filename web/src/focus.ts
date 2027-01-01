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
