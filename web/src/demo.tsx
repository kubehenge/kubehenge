import { useEffect, type JSX } from "react";

import { placeReason } from "./blocked";
import { stageLabel } from "./staging-context";

export const demoReason = "Not in the demo";

const writes = 'button[type="submit"], a[download], [data-write]';

const marker = "data-demo-off";

export function markDemoOff(root: ParentNode): void {
  const writing = [...root.querySelectorAll<HTMLElement>(`:is(${writes}):not([data-local])`)].filter(
    (el) =>
      !el.matches(`[${marker}][data-reason][aria-disabled="true"]`) &&
      el.textContent.trim() !== stageLabel &&
      el.closest("[data-demo-on]") === null,
  );
  for (const el of writing) {
    el.setAttribute(marker, "");
    el.setAttribute("aria-disabled", "true");
    el.dataset["reason"] = demoReason;
    el.title = demoReason;
    const menu = el.closest(".row-menu, .actions");
    const submit = el instanceof HTMLButtonElement && el.type === "submit";
    const noted = el.nextElementSibling?.matches("[data-demo-note]") === true;
    if (submit ? !noted : menu !== null && menu.querySelector("[data-demo-note]") === null) {
      const note = document.createElement("span");
      note.className = "action-reason";
      note.dataset["demoNote"] = "";
      note.textContent = demoReason;
      if (submit || menu?.matches(".row-menu") === true) {
        el.after(note);
      } else {
        menu?.append(note);
      }
    }
  }
  for (const note of root.querySelectorAll<HTMLElement>("[data-demo-note]")) {
    const before = note.previousElementSibling;
    const host = note.parentElement;
    const kept =
      host?.matches(".row-menu, .actions") === true
        ? host.querySelector(`[${marker}]`) !== null
        : before instanceof HTMLElement && before.hasAttribute(marker) && before.dataset["reason"] === demoReason;
    if (!kept) {
      note.remove();
    }
  }
}

function refuse(e: Event): void {
  if (e.target instanceof Element && e.target.closest(`[${marker}][data-reason="${demoReason}"]`) !== null) {
    e.preventDefault();
    e.stopPropagation();
  }
}

function place(e: Event): void {
  const off = e.target instanceof Element ? e.target.closest<HTMLElement>(`[${marker}]`) : null;
  if (off !== null) {
    placeReason({ currentTarget: off });
  }
}

function useDemoOff(demo: boolean): void {
  useEffect(() => {
    const watch = new MutationObserver(() => {
      markDemoOff(document.body);
    });
    if (demo) {
      markDemoOff(document.body);
      watch.observe(document.body, {
        childList: true,
        subtree: true,
        attributeFilter: ["aria-disabled", "data-reason"],
      });
      document.addEventListener("click", refuse, true);
      document.addEventListener("mouseover", place);
      document.addEventListener("focusin", place);
    }
    return () => {
      document.removeEventListener("mouseover", place);
      document.removeEventListener("focusin", place);
      watch.disconnect();
      document.removeEventListener("click", refuse, true);
    };
  }, [demo]);
}

export function DemoNotice({ demo }: { demo: boolean }): JSX.Element | null {
  useDemoOff(demo);
  return demo ? (
    <div className="demo-strip" role="note">
      <span className="demo-mark">Demo</span> Sample data. Outside assistants, changes, downloads and boot logs are off.
    </div>
  ) : null;
}
