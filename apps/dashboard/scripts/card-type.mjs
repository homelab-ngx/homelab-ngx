// The card type rule, measured on what the browser draws: a card's own content
// text uses at most two size-and-weight pairs and at most two colours. A card
// is a bordered box with an 8px radius (rounded-lg), a bordered rounded-md
// panel or a dialog, with everything nested in it. Content is titles, labels,
// values, descriptions, captions and inline messages. Control chrome and status
// pills (CHROME), pre output, the code editor and the terminal are not counted.
// The rule is styled in src/app.css and written up in infra's DESIGN.md.
import assert from "node:assert/strict";

const MAX = 2;

/** Controls and pills, whose text follows their own component, not the card. A
 * Help trigger is a button that holds a label, so it counts. */
const CHROME =
  'button:not(.cursor-help), .btn, .link, input, select, textarea, [role="tablist"], [role="radiogroup"], [role="switch"], .status-pill, label:has(> input[type="checkbox"], > input[type="radio"])';

function measure(chrome) {
  const shown = (el) => {
    const r = el.getBoundingClientRect();
    // 1px boxes are screen-reader text.
    return r.width > 1 && r.height > 1 && el.checkVisibility({ opacityProperty: true, visibilityProperty: true });
  };
  const cards = [...document.querySelectorAll("body *")].filter((el) => {
    if (/^(BUTTON|INPUT|SELECT|TEXTAREA|PRE)$/.test(el.tagName)) return false;
    if (el.getAttribute("role") === "dialog") return shown(el);
    const s = getComputedStyle(el);
    const radius = parseFloat(s.borderTopLeftRadius);
    const r = el.getBoundingClientRect();
    // At the 14px root rounded-lg is 7px and rounded-md 5.25px; pills are far
    // rounder. A rounded-md box is a panel when it is not a control group.
    const panel = radius >= 5 && /^(DIV|LI|P|LABEL|SECTION|DL)$/.test(el.tagName) && el.getAttribute("role") !== "group";
    const card = radius >= 6.5 || panel;
    return card && radius < 100 && parseFloat(s.borderTopWidth) >= 1 && parseFloat(s.borderLeftWidth) >= 1 && r.width >= 150 && r.height >= 36 && shown(el);
  });
  return cards.map((card) => {
    const styles = new Map();
    const colours = new Map();
    const add = (el, text) => {
      const s = getComputedStyle(el);
      const style = `${s.fontSize}/${s.fontWeight}`;
      if (!styles.has(style)) styles.set(style, text.slice(0, 40));
      const colour = el instanceof SVGElement ? s.fill : s.color;
      if (!colours.has(colour)) colours.set(colour, text.slice(0, 40));
    };
    const walker = document.createTreeWalker(card, NodeFilter.SHOW_TEXT);
    for (let node; (node = walker.nextNode()); ) {
      const text = node.textContent.trim().replace(/\s+/g, " ");
      const el = node.parentElement;
      // A glyph alone (an arrow, a middle dot) is a shape, not text.
      if (!el || !/[\p{L}\p{N}]/u.test(text) || el.closest(`option, script, style, pre, .cm-editor, .xterm, ${chrome}`) || !shown(el)) continue;
      add(el, text);
    }
    const name = card.getAttribute("aria-label") || card.querySelector("h1, h2, h3")?.textContent || card.textContent;
    return { name: name.trim().replace(/\s+/g, " ").slice(0, 40), styles: [...styles], colours: [...colours] };
  });
}

/** One line for each card on the page that breaks the cap, and how many cards were measured. */
export async function checkCards(page, label) {
  const cards = await page.evaluate(measure, CHROME);
  const list = (pairs) => pairs.map(([value, text]) => `${value} "${text}"`).join(", ");
  const broken = cards.flatMap((c) => [
    ...(c.styles.length > MAX ? [`${label}: card "${c.name}" has ${c.styles.length} text styles: ${list(c.styles)}`] : []),
    ...(c.colours.length > MAX ? [`${label}: card "${c.name}" has ${c.colours.length} text colours: ${list(c.colours)}`] : []),
  ]);
  return { broken, count: cards.length };
}

/** The measurement must still see a broken card, or a pass means nothing. */
export async function selfTestCards(page) {
  await page.evaluate(() => {
    const card = document.createElement("section");
    card.id = "card-type-self-test";
    card.setAttribute("aria-label", "Self test");
    card.style.cssText = "border:1px solid;border-radius:8px;width:300px;height:80px";
    card.innerHTML = ["12px;color:red", "14px;color:green", "16px;color:blue"].map((s) => `<p style="font-size:${s}">Text</p>`).join("");
    document.body.prepend(card);
  });
  const { broken } = await checkCards(page, "self test");
  await page.evaluate(() => document.getElementById("card-type-self-test").remove());
  assert.equal(broken.filter((line) => line.includes('"Self test"')).length, 2, "the card type check no longer sees a broken card");
}
