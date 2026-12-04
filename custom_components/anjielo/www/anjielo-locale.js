/*
 * Formats shared by the Anjielo dashboard cards, from the user's Home
 * Assistant profile (Settings → Profile → Localization): language, time zone,
 * number format, time format (12 / 24 h) and date format.
 *
 * The cards show no week or calendar, so the profile's "first day of the week"
 * has nothing to apply to; a card that adds one should read
 * hass.locale.first_weekday.
 *
 * Every function takes the `hass` object and works without it (English, the
 * browser's time zone).
 */

/* The user's language ("fr", "en-GB"…). */
export function language(hass) {
  return (hass && ((hass.locale && hass.locale.language) || hass.language)) || "en";
}

/* The time zone to show times in: Home Assistant's (profile "server") or,
   undefined, the browser's. */
export function timeZone(hass) {
  const tz =
    hass &&
    hass.locale &&
    hass.locale.time_zone === "server" &&
    hass.config &&
    hass.config.time_zone;
  if (!tz) return undefined;
  try {
    new Intl.DateTimeFormat("en", { timeZone: tz });
    return tz;
  } catch {
    return undefined; // unknown to this browser: its own
  }
}

/* Locale for a format that is set to "language" or "system" (the browser's). */
function localeOf(hass, setting) {
  return setting === "system" ? undefined : language(hass);
}

/* 12-hour clock? As set in the profile, else the one of the language (or of
   the system). */
export function hour12(hass) {
  const f = hass && hass.locale && hass.locale.time_format;
  if (f === "12") return true;
  if (f === "24") return false;
  const cycle = new Intl.DateTimeFormat(localeOf(hass, f), { hour: "numeric" }).resolvedOptions()
    .hourCycle;
  return cycle === "h11" || cycle === "h12";
}

/* "08:05" on a 24-hour clock, "8:05 AM" on a 12-hour one; seconds on request. */
export function formatTime(hass, date, { seconds = false } = {}) {
  const h12 = hour12(hass);
  const opts = {
    hour: h12 ? "numeric" : "2-digit",
    minute: "2-digit",
    hour12: h12,
    timeZone: timeZone(hass),
  };
  if (seconds) opts.second = "2-digit";
  return new Date(date).toLocaleTimeString(language(hass), opts);
}

/* Day and short month ("30 Nov" / "Nov 30"), in the order of the profile's
   date format: day first for Day-Month-Year, month first for Month-Day-Year
   and Year-Month-Day, else the language's (or the system's). */
export function formatShortDate(hass, date) {
  const f = hass && hass.locale && hass.locale.date_format;
  const fmt = new Intl.DateTimeFormat(localeOf(hass, f), {
    day: "numeric",
    month: "short",
    timeZone: timeZone(hass),
  });
  if (f !== "DMY" && f !== "MDY" && f !== "YMD") return fmt.format(new Date(date));
  const p = Object.fromEntries(fmt.formatToParts(new Date(date)).map((x) => [x.type, x.value]));
  return f === "DMY" ? `${p.day} ${p.month}` : `${p.month} ${p.day}`;
}

/* "Monday, November 30" / "lundi 30 novembre": a day heading, in the language. */
export function formatDayLabel(hass, date) {
  return new Date(date).toLocaleDateString(language(hass), {
    weekday: "long",
    day: "numeric",
    month: "long",
    timeZone: timeZone(hass),
  });
}

/* Day number (days since 1970) of a date in the card's time zone. */
export function dayNumber(hass, date) {
  const p = {};
  for (const { type, value } of new Intl.DateTimeFormat("en-US", {
    timeZone: timeZone(hass),
    year: "numeric",
    month: "numeric",
    day: "numeric",
  }).formatToParts(new Date(date)))
    p[type] = Number(value);
  return Date.UTC(p.year, p.month - 1, p.day) / 86400000;
}

/* Locales of the profile's number formats (as in Home Assistant's frontend). */
const NUMBER_LOCALES = {
  comma_decimal: "en-US",
  decimal_comma: "de",
  space_comma: "fr",
  quote_decimal: "de-CH",
};

/* A number in the profile's number format. */
export function formatNumber(hass, n, options = {}) {
  const f = hass && hass.locale && hass.locale.number_format;
  if (f === "none") {
    return new Intl.NumberFormat(language(hass), { ...options, useGrouping: false }).format(n);
  }
  const locale = NUMBER_LOCALES[f] || localeOf(hass, f);
  const out = new Intl.NumberFormat(locale, options).format(n);
  // French groups with a narrow no-break space; Home Assistant shows a plain one.
  return f === "space_comma" ? out.replace(/[\u202f\u00a0]/g, " ") : out;
}
