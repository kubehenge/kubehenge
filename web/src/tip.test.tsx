import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import { Info } from "./ui";

const open = (): HTMLElement => {
  render(
    <div className="wizard">
      <Info about="Distribution">The explanation.</Info>
      <div className="actions" />
    </div>,
  );
  fireEvent.click(screen.getByRole("button", { name: "About Distribution" }));
  return screen.getByText("The explanation.");
};

const rects = new Map([
  ["actions", new DOMRect(0, 500, 800, 50)],
  ["info-text", new DOMRect(0, 470, 300, 60)],
]);
const rectOf = (e: Element): DOMRect => rects.get(e.classList.item(0) ?? "") ?? new DOMRect(0, 440, 20, 20);

const liftOf = (e: Element): number =>
  e instanceof HTMLElement ? Number(e.style.marginBlockStart.replace("px", "")) : 0;

const escape = (): KeyboardEvent => {
  const e = new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true });
  fireEvent(document.body, e);
  return e;
};

describe("an explanation", () => {
  it("closes on Escape and leaves what is under it", () => {
    const under = vi.fn<() => void>();
    window.addEventListener("keydown", under);
    const tip = open();
    expect(escape()).toHaveProperty("defaultPrevented", true);
    expect(tip).not.toBeVisible();
    expect(under).not.toHaveBeenCalled();
    expect(escape()).toHaveProperty("defaultPrevented", false);
    expect(under).toHaveBeenCalledOnce();
    window.removeEventListener("keydown", under);
  });

  it("opens above its button where it would cover the buttons under the form", () => {
    const top = vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function rect(this: Element) {
      return rectOf(this);
    });
    expect(open().style.marginBlockStart).toBe("-94px");
    top.mockRestore();
  });

  it("opens in the same place the second time", () => {
    const top = vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function rect(this: Element) {
      const at = rectOf(this);
      return new DOMRect(at.x, at.y + liftOf(this), at.width, at.height);
    });
    const tip = open();
    const toggle = screen.getByRole("button", { name: "About Distribution" });
    fireEvent.click(toggle);
    fireEvent.click(toggle);
    expect(tip.style.marginBlockStart).toBe("-94px");
    top.mockRestore();
  });
});
