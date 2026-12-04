// Formats of the dashboard cards follow the user's Home Assistant profile
// (Settings → Profile → Localization). Run with `node --test tests/js/`.
import assert from "node:assert/strict";
import test from "node:test";

import {
  dayNumber,
  formatDayLabel,
  formatNumber,
  formatShortDate,
  formatTime,
  hour12,
  language,
  timeZone,
} from "../../custom_components/anjielo/www/anjielo-locale.js";

// 2026-11-30 07:05:09 UTC: 08:05 in Paris, 02:05 in New York.
const AT = new Date("2026-11-30T07:05:09Z");

function hass(locale = {}, config = { time_zone: "Europe/Paris" }) {
  return {
    language: "en",
    locale: {
      language: "en",
      number_format: "language",
      time_format: "language",
      date_format: "language",
      time_zone: "server",
      first_weekday: "language",
      ...locale,
    },
    config,
  };
}

test("language: the profile's, then hass.language, then English", () => {
  assert.equal(language(hass({ language: "fr" })), "fr");
  assert.equal(language({ language: "de" }), "de");
  assert.equal(language(undefined), "en");
});

test("time zone: the server's when chosen, else the browser's", () => {
  assert.equal(timeZone(hass({ time_zone: "server" })), "Europe/Paris");
  assert.equal(timeZone(hass({ time_zone: "local" })), undefined);
  assert.equal(timeZone(hass({ time_zone: "server" }, { time_zone: "Not/AZone" })), undefined);
});

test("12 / 24-hour clock: as set, else the language's", () => {
  assert.equal(hour12(hass({ time_format: "12" })), true);
  assert.equal(hour12(hass({ time_format: "24", language: "en-US" })), false);
  assert.equal(hour12(hass({ time_format: "language", language: "en-US" })), true);
  assert.equal(hour12(hass({ time_format: "language", language: "fr" })), false);
});

test("formatTime: time zone, clock and seconds", () => {
  assert.equal(formatTime(hass({ time_format: "24" }), AT), "08:05");
  assert.equal(formatTime(hass({ time_format: "24" }), AT, { seconds: true }), "08:05:09");
  assert.equal(
    formatTime(hass({ time_format: "12" }, { time_zone: "America/New_York" }), AT),
    "2:05 AM",
  );
  assert.equal(formatTime(hass({ language: "fr", time_format: "language" }), AT), "08:05");
});

test("formatShortDate: order of the profile's date format", () => {
  assert.equal(formatShortDate(hass({ date_format: "DMY" }), AT), "30 Nov");
  assert.equal(formatShortDate(hass({ date_format: "MDY" }), AT), "Nov 30");
  assert.equal(formatShortDate(hass({ date_format: "YMD" }), AT), "Nov 30");
  assert.equal(formatShortDate(hass({ date_format: "language", language: "fr" }), AT), "30 nov.");
});

test("formatDayLabel: weekday and date in the language, in the time zone", () => {
  assert.equal(formatDayLabel(hass({ language: "fr" }), AT), "lundi 30 novembre");
  // 02:05 in New York is still Monday; 23:30 UTC on Sunday is Monday in Paris.
  const late = new Date("2026-11-29T23:30:00Z");
  assert.equal(formatDayLabel(hass({ language: "en" }), late), "Monday, November 30");
});

test("dayNumber: days since 1970 in the card's time zone", () => {
  const late = new Date("2026-11-29T23:30:00Z");
  assert.equal(dayNumber(hass(), late), dayNumber(hass(), AT));
  assert.equal(
    dayNumber(hass({ time_zone: "server" }, { time_zone: "UTC" }), late) + 1,
    dayNumber(hass(), AT),
  );
});

test("formatNumber: every number format of the profile", () => {
  const n = 1234567.89;
  assert.equal(formatNumber(hass({ number_format: "comma_decimal" }), n), "1,234,567.89");
  assert.equal(formatNumber(hass({ number_format: "decimal_comma" }), n), "1.234.567,89");
  assert.equal(formatNumber(hass({ number_format: "space_comma" }), n), "1 234 567,89");
  assert.equal(formatNumber(hass({ number_format: "quote_decimal" }), n), "1'234'567.89");
  assert.equal(formatNumber(hass({ number_format: "none" }), n), "1234567.89");
  assert.equal(formatNumber(hass({ number_format: "language", language: "en" }), 12), "12");
});
