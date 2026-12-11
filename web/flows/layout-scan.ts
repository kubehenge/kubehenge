/* eslint-disable -- one self-contained function that runs inside the page, written for the browser and read like a script, not like the app's code. */
// The layout check's page-side half: what in the page overlaps or is cut off. Playwright runs
// inspectPage() inside the page, so it uses nothing from outside itself.

/** One fault: its kind, the element, the other element it meets and the numbers that show it. */
export interface Finding {
  kind:
    | "controls overlap"
    | "content scrolls sideways"
    | "control over text"
    | "content clipped"
    | "page scrolls sideways"
    | "outside the window";
  a: string;
  b?: string;
  detail?: string;
}

/** What one pass found: the page as it is, and what each button it pressed opened that was not there before. */
export interface Pass {
  base: Finding[];
  opened: Finding[];
  /** The button to carry on from, when the page was left somewhere the pass could not close. */
  next: number | undefined;
}

export async function inspectPage({ press, from }: { press: boolean; from: number }): Promise<Pass> {
  const scan = (): Finding[] => {
    const found: Finding[] = [];
    // The page does not change during a scan, so each element's style and box are read once.
    const styles = new WeakMap<Element, CSSStyleDeclaration>();
    const getStyle = (el: Element): CSSStyleDeclaration => {
      let st = styles.get(el);
      if (st === undefined) {
        st = getComputedStyle(el);
        styles.set(el, st);
      }
      return st;
    };
    const rects = new WeakMap<Element, DOMRect>();
    const getRect = (el: Element): DOMRect => {
      let r = rects.get(el);
      if (r === undefined) {
        r = el.getBoundingClientRect();
        rects.set(el, r);
      }
      return r;
    };
    // A rectangle that overlaps another by a pixel or less is a shared border, not an overlap.
    const slack = 1.5;
    const interactive = "button, a, input, select, textarea, [role=button], [role=tab]";
    const isVisible = (el: Element): boolean =>
      el.checkVisibility({ visibilityProperty: true, opacityProperty: true, contentVisibilityAuto: true });

    const classes = (el: Element): string =>
      [...el.classList]
        .slice(0, 2)
        .map((c) => "." + c)
        .join("");
    const one = (el: Element): string => el.localName + (el.id === "" ? "" : "#" + el.id) + classes(el);
    const selector = (el: Element): string => {
      const path: string[] = [];
      for (let cur: Element | null = el; cur !== null && path.length < 3; cur = cur.parentElement) {
        path.unshift(one(cur));
        if (cur.id !== "") {
          break;
        }
      }
      const own = (el instanceof HTMLElement ? el.innerText : (el.textContent ?? "")).replace(/\s+/gu, " ").trim();
      const name = own !== "" ? own : (el.getAttribute("aria-label") ?? el.getAttribute("placeholder") ?? "");
      return path.join(" > ") + (name === "" ? "" : ' "' + name.slice(0, 50) + '"');
    };

    // The part of a box that its ancestors that cut off or scroll their content leave showing.
    interface Box {
      left: number;
      top: number;
      right: number;
      bottom: number;
    }
    const shown = (el: Element, rect: Box, own = false): Box | undefined => {
      let box = { left: rect.left, top: rect.top, right: rect.right, bottom: rect.bottom };
      let escaping = getStyle(el).position === "absolute";
      if (getStyle(el).position === "fixed") {
        return box;
      }
      for (let a: Element | null = own ? el : el.parentElement; a !== null; a = a.parentElement) {
        const s = getStyle(a);
        if (escaping) {
          if (s.position === "static") {
            continue;
          }
          escaping = false;
        }
        if (s.position === "fixed" && a.localName === "dialog") {
          break;
        }
        const r = getRect(a);
        if (s.overflowX !== "visible") {
          box = {
            ...box,
            left: Math.max(box.left, r.left + a.clientLeft),
            right: Math.min(box.right, r.left + a.clientLeft + a.clientWidth),
          };
        }
        if (s.overflowY !== "visible") {
          box = {
            ...box,
            top: Math.max(box.top, r.top + a.clientTop),
            bottom: Math.min(box.bottom, r.top + a.clientTop + a.clientHeight),
          };
        }
      }
      return box.right - box.left > 1 && box.bottom - box.top > 1 ? box : undefined;
    };
    const meet = (p: Box, q: Box): string | undefined => {
      const w = Math.min(p.right, q.right) - Math.max(p.left, q.left);
      const h = Math.min(p.bottom, q.bottom) - Math.max(p.top, q.top);
      return w > slack && h > slack ? Math.round(w) + "x" + Math.round(h) + "px" : undefined;
    };

    // An open dialog or menu covers the page on purpose, so it is checked alone.
    const open =
      document.querySelector("dialog[open]") ??
      [...document.querySelectorAll("[popover]")].find((e) => e.matches(":popover-open")) ??
      // The runs drawer covers the page's whole width on a narrow window, as a sheet does.
      [...document.querySelectorAll("aside.runs")].find((e) => e.getBoundingClientRect().left <= 1);
    const root: ParentNode = open ?? document;
    if (open !== undefined) {
      const r = open.getBoundingClientRect();
      if (r.left < -slack || r.right > innerWidth + slack) {
        found.push({
          kind: "outside the window",
          a: selector(open),
          detail: Math.round(r.left) + " to " + Math.round(r.right) + " of " + innerWidth,
        });
      }
    }

    // A bar that sticks to the window's edge lies over what scrolls beneath it, on purpose.
    const sticks = (el: Element): boolean => {
      for (let a: Element | null = el; a !== null; a = a.parentElement) {
        const p = getStyle(a).position;
        if (p === "sticky" || p === "fixed") {
          return true;
        }
      }
      return false;
    };
    const hiddenOnPurpose = (el: Element): boolean => {
      const s = getStyle(el);
      return s.clip !== "auto" || s.clipPath !== "none";
    };

    const controls: { el: Element; box: Box }[] = [];
    for (const el of root.querySelectorAll(interactive)) {
      const r = getRect(el);
      if (r.width <= 1 || r.height <= 1 || !isVisible(el) || hiddenOnPurpose(el)) {
        continue;
      }
      const box = shown(el, r);
      if (box !== undefined) {
        controls.push({ el, box });
      }
    }
    for (const [i, p] of controls.entries()) {
      for (const q of controls.slice(i + 1)) {
        if (p.el.contains(q.el) || q.el.contains(p.el) || (sticks(p.el) !== sticks(q.el) && open === undefined)) {
          continue;
        }
        const size = meet(p.box, q.box);
        if (size !== undefined) {
          found.push({ kind: "controls overlap", a: selector(p.el), b: selector(q.el), detail: size });
        }
      }
    }

    // Text is measured by its own line boxes, so a control beside a paragraph is not over it.
    const words = document.createTreeWalker(root instanceof Document ? document.body : root, NodeFilter.SHOW_TEXT);
    const range = document.createRange();
    for (let n = words.nextNode(); n !== null; n = words.nextNode()) {
      const parent = n.parentElement;
      if (
        parent === null ||
        (n.textContent ?? "").trim() === "" ||
        ["SCRIPT", "STYLE", "OPTION"].includes(parent.tagName) ||
        !isVisible(parent)
      ) {
        continue;
      }
      range.selectNodeContents(n);
      for (const line of range.getClientRects()) {
        const box = shown(parent, line, true);
        if (box === undefined) {
          continue;
        }
        for (const c of controls) {
          if (
            c.el.contains(n) ||
            n.parentElement?.closest(interactive)?.contains(c.el) === true ||
            (sticks(parent) !== sticks(c.el) && open === undefined)
          ) {
            continue;
          }
          const size = meet(box, c.box);
          if (size !== undefined) {
            found.push({
              kind: "control over text",
              a: selector(c.el),
              b: selector(parent) + ' "' + (n.textContent ?? "").trim().slice(0, 40) + '"',
              detail: size,
            });
          }
        }
      }
    }

    // A box that scrolls its content sideways hides some of it, such as the last column's buttons, with
    // nothing to tell the person. Code and logs scroll on purpose.
    for (const el of (root instanceof Document ? document.body : (root as Element)).querySelectorAll("*")) {
      const s = getStyle(el);
      if (
        (s.overflowX === "auto" || s.overflowX === "scroll") &&
        !["PRE", "TEXTAREA", "INPUT", "SELECT"].includes(el.tagName) &&
        el.closest("pre") === null &&
        el.scrollWidth > el.clientWidth + 1 &&
        el.clientWidth > 1 &&
        isVisible(el)
      ) {
        found.push({
          kind: "content scrolls sideways",
          a: selector(el),
          detail: "content " + el.scrollWidth + "px in " + el.clientWidth + "px",
        });
      }
    }

    // A box that cuts its content off at the side, other than by an ellipsis, hides what is there.
    for (const el of (root instanceof Document ? document.body : (root as Element)).querySelectorAll("*")) {
      const s = getStyle(el);
      // Text hidden for all but screen readers is cut off on purpose.
      const hidden = s.clip !== "auto" || s.clipPath !== "none";
      if (
        (s.overflowX !== "hidden" && s.overflowX !== "clip") ||
        s.textOverflow === "ellipsis" ||
        el.clientWidth <= 1 ||
        hidden ||
        ["INPUT", "TEXTAREA", "SELECT"].includes(el.tagName)
      ) {
        continue;
      }
      if (el.scrollWidth > el.clientWidth + 1 && isVisible(el)) {
        found.push({
          kind: "content clipped",
          a: selector(el),
          detail: "content " + el.scrollWidth + "px in " + el.clientWidth + "px",
        });
      }
    }
    if (document.documentElement.scrollWidth > document.documentElement.clientWidth) {
      found.push({
        kind: "page scrolls sideways",
        a: "page",
        detail: document.documentElement.scrollWidth + "px in " + document.documentElement.clientWidth + "px",
      });
    }
    // The same pair seen twice, such as one text over one control in two lines, is one fault.
    const seen = new Set<string>();
    return found.filter((f) => {
      const key = f.kind + "|" + f.a + "|" + (f.b ?? "");
      return seen.has(key) ? false : (seen.add(key), true);
    });
  };

  const base = scan();
  const opened: Finding[] = [];
  if (!press) {
    return { base, opened, next: undefined };
  }
  const known = new Set(base.map((f) => f.kind + "|" + f.a + "|" + (f.b ?? "")));
  // A click's handler has run by now and React has flushed it, so one frame is enough for the page to show it.
  // A frame that never comes, as when the page's rendering is held, must not hang the pass: a timer ends the wait.
  const pause = async (): Promise<void> =>
    new Promise((r) => {
      requestAnimationFrame(() => r());
      setTimeout(r, 250);
    });
  const here = location.pathname;
  const signature = (b: HTMLButtonElement): string =>
    b.className + "|" + (b.getAttribute("aria-label") ?? b.innerText).replace(/\d+/gu, "#").slice(0, 40);
  const buttons = [...document.querySelectorAll("button")].filter(
    (b) =>
      !b.disabled &&
      b.checkVisibility() &&
      b.getBoundingClientRect().width > 0 &&
      !/sign out/iu.test(b.innerText + (b.getAttribute("aria-label") ?? "")),
  );
  // Rows of one table have the same buttons, so one of each is pressed.
  const done = new Set<string>();
  const watch = new MutationObserver(() => undefined);
  watch.observe(document.body, { subtree: true, childList: true, attributes: true, characterData: true });
  for (const [i, b] of buttons.entries()) {
    if (i < from || done.has(signature(b)) || b.closest("dialog") !== null) {
      continue;
    }
    done.add(signature(b));
    watch.takeRecords();
    b.click();
    await pause();
    // A press that changed nothing in the page and opened nothing leaves the page as it was scanned.
    const changed =
      watch.takeRecords().length > 0 ||
      document.querySelector("dialog[open], aside.runs") !== null ||
      [...document.querySelectorAll("[popover]")].some((e) => e.matches(":popover-open")) ||
      location.pathname !== here;
    for (const f of changed ? scan() : []) {
      const k = f.kind + "|" + f.a + "|" + (f.b ?? "");
      if (!known.has(k)) {
        known.add(k);
        opened.push(f);
      }
    }
    // Back to the page: the dialog's close button, the menu's toggle once more, the drawer's fold.
    const dialog = document.querySelector<HTMLDialogElement>("dialog[open]");
    const popover = [...document.querySelectorAll("[popover]")].find((e) => e.matches(":popover-open"));
    if (dialog !== null) {
      dialog.querySelector<HTMLButtonElement>(".dialog-close")?.click();
      // A dialog without that button, such as the command palette, closes as Escape closes it.
      if (dialog.open) {
        dialog.close();
      }
    } else if (popover !== undefined) {
      (popover as HTMLElement).hidePopover();
    } else if (document.querySelector("aside.runs") !== null) {
      document.querySelector<HTMLButtonElement>("aside.runs .runs-head button")?.click();
    }
    await pause();
    if (location.pathname !== here || document.querySelector("dialog[open], aside.runs") !== null) {
      watch.disconnect();
      return { base, opened, next: i + 1 };
    }
  }
  watch.disconnect();
  return { base, opened, next: undefined };
}
