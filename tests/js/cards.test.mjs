// Every text of the dashboard cards exists in English and in French.
// Run with `node --test tests/js/`.
import assert from "node:assert/strict";
import test from "node:test";

// The minimum a card module needs to load outside a browser.
globalThis.HTMLElement ??= class {};
globalThis.customElements ??= { get: () => undefined, define: () => {} };
globalThis.window ??= globalThis;
globalThis.document ??= { documentElement: { lang: "en" } };

const CARDS = ["anjielo-talk-card.js", "anjielo-activity-card.js", "anjielo-zone-card.js"];

for (const card of CARDS) {
  test(`${card}: same texts in English and French`, async () => {
    const { TRANSLATIONS } = await import(`../../custom_components/anjielo/www/${card}`);
    assert.deepEqual(Object.keys(TRANSLATIONS).sort(), ["en", "fr"]);
    const en = Object.keys(TRANSLATIONS.en).sort();
    const fr = Object.keys(TRANSLATIONS.fr).sort();
    assert.deepEqual(fr, en);
    for (const key of fr) assert.ok(TRANSLATIONS.fr[key], `fr.${key} is empty`);
  });
}

test("every card registers in the card picker", async () => {
  for (const card of CARDS) await import(`../../custom_components/anjielo/www/${card}`);
  const types = (window.customCards || []).map((c) => c.type).sort();
  assert.deepEqual(types, ["anjielo-activity-card", "anjielo-talk-card", "anjielo-zone-card"]);
});
