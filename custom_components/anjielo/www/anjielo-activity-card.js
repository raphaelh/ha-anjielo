/*
 * Anjielo activity card: the intercom's history, one line per ring, opening
 * and detection, with its photo. A tap on a photo shows it full screen. Today
 * is open, the days before are folded; in "All", detections in a row fold
 * into one summary line in their place, unfolded just below it on a tap.
 *
 * Served by the integration with the talk card. Data: GET /api/anjielo/activity
 * (lines, signed photo links) and the anjielo/activity/subscribe websocket
 * command (the card reloads when the log changes).
 *
 *   type: custom:anjielo-activity-card
 *   kinds: [doorbell, gate, lock, motion, alert]  # optional. Default: rings and
 *                                  # alerts, gate / lock when their open button is
 *                                  # not hidden on the device page, motion when
 *                                  # "Motion detection" is on
 *   days: 7                        # optional: how far back the card goes
 *   max_rows: 30                   # optional: lines loaded at once ("Show more" for the next)
 *   title: Activity                # optional: a header ("" for none)
 *   device_id: …                   # optional: the intercom (the bridge's device id), first by default
 *   labels:                        # optional, to override the texts (by default in
 *     doorbell: Doorbell           # Home Assistant's language: English or French)
 */

const VERSION = "0.1.0";

// Dates, times and numbers in the formats of the user's profile (shared by the cards).
const { dayNumber, formatDayLabel, formatNumber, formatTime, language } = await import(
  `./anjielo-locale.js${new URL(import.meta.url).search}`
);

export const TRANSLATIONS = {
  en: {
    card_name: "Anjielo activity",
    card_description: "The intercom's history: rings, openings and detections with their photos.",
    title: "Activity",
    doorbell: "Doorbell",
    gate: "Gate opened",
    lock: "Lock opened",
    from_ha: "{label} from Home Assistant",
    motion: "Motion",
    human: "Person",
    alert: "Alert",
    alert_with: "Alert: {subtype}",
    alert_motion: "motion",
    alert_human: "person",
    alert_doorbell: "doorbell",
    alert_sound: "sound",
    alert_tamper: "tamper",
    alert_call: "call",
    alert_unknown: "unknown",
    today: "Today",
    yesterday: "Yesterday",
    empty: "Nothing in the last {days} days",
    more: "Show more",
    loading: "Loading…",
    photo_pending: "Photo…",
    chip_all: "All",
    chip_rings: "Rings",
    chip_openings: "Openings",
    chip_detections: "Detections",
    close: "Close",
    error: "Activity unavailable",
    editor_kinds: "Events",
    editor_kinds_help:
      "None ticked: rings and alerts, openings whose button is not hidden on the device page, motion when detection is on",
    editor_days: "Days shown",
    editor_max_rows: "Lines loaded at once",
    editor_title: "Title",
  },
  fr: {
    card_name: "Activité Anjielo",
    card_description:
      "L'historique de l'interphone : sonneries, ouvertures et détections avec leurs photos.",
    title: "Activité",
    doorbell: "Sonnette",
    gate: "Portail ouvert",
    lock: "Porte ouverte",
    from_ha: "{label} depuis Home Assistant",
    motion: "Mouvement",
    human: "Personne",
    alert: "Alerte",
    alert_with: "Alerte : {subtype}",
    alert_motion: "mouvement",
    alert_human: "personne",
    alert_doorbell: "sonnette",
    alert_sound: "son",
    alert_tamper: "sabotage",
    alert_call: "appel",
    alert_unknown: "inconnue",
    today: "Aujourd'hui",
    yesterday: "Hier",
    empty: "Rien ces {days} derniers jours",
    more: "Afficher plus",
    loading: "Chargement…",
    photo_pending: "Photo…",
    chip_all: "Tout",
    chip_rings: "Sonneries",
    chip_openings: "Ouvertures",
    chip_detections: "Détections",
    close: "Fermer",
    error: "Activité indisponible",
    editor_kinds: "Évènements",
    editor_kinds_help:
      "Aucun coché : sonneries et alertes, ouvertures dont le bouton n'est pas masqué sur la page de l'appareil, mouvements si la détection est activée",
    editor_days: "Jours affichés",
    editor_max_rows: "Lignes chargées à la fois",
    editor_title: "Titre",
  },
};

function texts(language) {
  const lang = String(language || "en")
    .toLowerCase()
    .split(/[-_]/)[0];
  return { ...TRANSLATIONS.en, ...(TRANSLATIONS[lang] || {}) };
}

const KINDS = ["doorbell", "gate", "lock", "motion", "alert"];
const ICONS = {
  doorbell: "mdi:doorbell",
  gate: "mdi:gate-open",
  lock: "mdi:lock-open-variant",
  motion: "mdi:motion-sensor",
  human: "mdi:walk",
  alert: "mdi:bell-alert",
};
const CHIPS = [
  { key: "all", kinds: KINDS },
  { key: "rings", kinds: ["doorbell"] },
  { key: "openings", kinds: ["gate", "lock"] },
  { key: "detections", kinds: ["motion", "alert"] },
];
const PHOTO_WAIT_MS = 30000; // a line without photo yet: the photo comes within 30 s
const DOORBELL_PHOTO_WAIT_MS = 90000; // while it rings the bridge keeps trying for 60 s
const CHIP_STORAGE = "anjielo-activity-card.chip";

function loadChip() {
  try {
    return localStorage.getItem(CHIP_STORAGE) || "all";
  } catch {
    return "all";
  }
}
function saveChip(chip) {
  try {
    localStorage.setItem(CHIP_STORAGE, chip);
  } catch {
    /* private mode */
  }
}

const esc = (s) => String(s).replace(/[&<>"']/g, (c) => `&#${c.charCodeAt(0)};`);

const STYLE = `
  :host { display: block; }
  ha-card { overflow: hidden; }
  .head { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; padding: 12px 16px 4px; }
  .title { font-size: 20px; font-weight: 400; line-height: 32px; margin-right: auto;
           color: var(--ha-card-header-color, var(--primary-text-color)); }
  .chips { display: flex; gap: 6px; flex-wrap: wrap; }
  .chip { font: inherit; font-size: 13px; padding: 4px 12px; border-radius: 16px; cursor: pointer;
          color: var(--primary-text-color); background: transparent;
          border: 1px solid var(--divider-color, #e0e0e0); }
  .chip.on { color: var(--text-primary-color, #fff); background: var(--primary-color, #03a9f4);
             border-color: var(--primary-color, #03a9f4); }
  .list { padding: 0 0 8px; }
  .day { display: flex; align-items: center; gap: 6px; width: 100%; box-sizing: border-box;
         padding: 10px 16px 4px; font: inherit; font-size: 13px; font-weight: 500; text-align: left;
         color: var(--secondary-text-color); background: none; border: 0; cursor: pointer; }
  .day .d { text-transform: capitalize; }
  .day .c { margin-left: auto; font-weight: 400; }
  .day .chev { transition: transform .15s; }
  .day.closed .chev { transform: rotate(-90deg); }
  .summary { cursor: pointer; }
  .summary .label { font-weight: 500; }
  .summary .chev { flex: none; --mdc-icon-size: 18px; color: var(--secondary-text-color); align-self: center; }
  .summary .chev.up { transform: rotate(180deg); }
  .row.sub { padding-left: 50px; min-height: 36px; }
  .row.sub .icon { display: none; }
  .row { display: flex; align-items: center; gap: 10px; padding: 2px 16px; min-height: 40px; }
  .icon { flex: none; width: 24px; height: 24px; border-radius: 12px; display: flex;
          align-items: center; justify-content: center; color: var(--kind-color); --mdc-icon-size: 16px;
          background: color-mix(in srgb, var(--kind-color) 15%, transparent); }
  .row.doorbell { --kind-color: var(--primary-color, #03a9f4); }
  .row.gate, .row.lock { --kind-color: var(--success-color, #43a047); }
  .row.motion { --kind-color: var(--state-icon-color, #44739e); }
  .row.alert { --kind-color: var(--warning-color, #ffa600); }
  .text { flex: 1 1 auto; min-width: 0; display: flex; align-items: baseline; gap: 8px; }
  .label { font-size: 14px; color: var(--primary-text-color);
           overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .time { flex: none; font-size: 13px; color: var(--secondary-text-color); font-variant-numeric: tabular-nums; }
  .thumb { flex: none; width: 64px; aspect-ratio: 16 / 9; border-radius: 8px; overflow: hidden; padding: 0;
           border: 0; cursor: pointer; background: var(--secondary-background-color, #eee); position: relative; }
  .thumb img { width: 100%; height: 100%; object-fit: cover; display: block; }
  .thumb .n { position: absolute; right: 4px; bottom: 4px; font-size: 11px; padding: 0 5px;
              border-radius: 8px; color: #fff; background: rgba(0, 0, 0, .6); }
  .nophoto { flex: none; width: 64px; text-align: center; font-size: 12px; color: var(--secondary-text-color); }
  .msg { padding: 16px; color: var(--secondary-text-color); text-align: center; }
  .more { display: block; margin: 4px auto 8px; font: inherit; font-size: 14px; cursor: pointer;
          color: var(--primary-color, #03a9f4); background: none; border: 0; padding: 8px 16px; }
  /* A modal <dialog>: drawn in the top layer, above the dashboard whatever its layout. */
  .viewer { width: 100vw; height: 100vh; max-width: none; max-height: none; margin: 0; padding: 0;
            border: 0; background: #000; touch-action: pan-y; }
  .viewer[open] { display: flex; flex-direction: column; }
  .viewer::backdrop { background: rgba(0, 0, 0, .5); }
  .viewer img { flex: 1 1 auto; min-height: 0; width: 100%; object-fit: contain; user-select: none; }
  .bar { display: flex; align-items: center; gap: 8px; padding: 8px 12px; color: #fff; }
  .bar .cap { flex: 1 1 auto; font-size: 14px; }
  .bar button { font: inherit; color: #fff; background: rgba(255, 255, 255, .15); border: 0;
                border-radius: 18px; min-width: 36px; height: 36px; padding: 0 10px; cursor: pointer; }
  .bar button:disabled { opacity: .3; cursor: default; }
  [hidden] { display: none !important; }
`;

class AnjieloActivityCard extends HTMLElement {
  constructor() {
    super();
    this._lines = [];
    this._defaults = null; // default_kinds from the API
    this._more = false;
    this._loading = false;
    this._error = null;
    this._chip = loadChip();
    this._toggled = new Set(); // days whose open / folded state the user changed
    this._detOpen = new Set(); // folded detections shown one per line (oldest line id)
    this._unsub = null;
    this._reloadTimer = null;
    this._viewer = null; // { photos: [{url, time, line, n}], index }
    this._onKey = (ev) => this._viewerKey(ev);
  }

  static getStubConfig() {
    return {};
  }

  static getConfigForm() {
    const T = texts(document.documentElement.lang);
    return {
      schema: [
        {
          name: "kinds",
          selector: {
            select: {
              multiple: true,
              mode: "list",
              options: KINDS.map((k) => ({ value: k, label: T[k] })),
            },
          },
        },
        { name: "days", selector: { number: { min: 1, max: 365, mode: "box" } } },
        { name: "max_rows", selector: { number: { min: 5, max: 200, mode: "box" } } },
        { name: "title", selector: { text: {} } },
      ],
      computeLabel: (s) => T[`editor_${s.name}`],
      computeHelper: (s) => (s.name === "kinds" ? T.editor_kinds_help : undefined),
    };
  }

  setConfig(config) {
    const c = config || {};
    this._config = {
      kinds:
        Array.isArray(c.kinds) && c.kinds.length ? c.kinds.filter((k) => KINDS.includes(k)) : null,
      days: Number(c.days) > 0 ? Number(c.days) : 7,
      max_rows: Number(c.max_rows) > 0 ? Math.min(200, Number(c.max_rows)) : 30,
      title: c.title,
      device_id: c.device_id || null,
    };
    this._userLabels = c.labels || {};
    this._render();
    if (this._hass) this._reload();
  }

  get _labels() {
    return { ...texts(language(this._hass)), ...(this._userLabels || {}) };
  }

  /* A count in the profile's number format. */
  _n(x) {
    return formatNumber(this._hass, x);
  }

  set hass(hass) {
    const first = !this._hass;
    this._hass = hass;
    if (first && this._config) {
      this._reload();
      this._subscribe();
    }
  }

  getCardSize() {
    return 6;
  }

  getGridOptions() {
    return { columns: 12, min_columns: 6, rows: "auto" };
  }

  connectedCallback() {
    if (this._hass && this._config) {
      this._reload();
      this._subscribe();
    }
  }

  disconnectedCallback() {
    this._unsubscribe();
    this._closeViewer();
  }

  /* --- data ---------------------------------------------------------------- */
  _subscribe() {
    if (this._unsub || !this._hass || !this.isConnected) return;
    const p = this._hass.connection.subscribeMessage(() => this._scheduleReload(), {
      type: "anjielo/activity/subscribe",
    });
    this._unsub = p;
    p.catch(() => {
      if (this._unsub === p) this._unsub = null;
    });
  }

  _unsubscribe() {
    const p = this._unsub;
    this._unsub = null;
    if (p) p.then((unsub) => unsub()).catch(() => {});
  }

  _scheduleReload() {
    clearTimeout(this._reloadTimer);
    this._reloadTimer = setTimeout(() => this._reload(), 500); // a line and its photo come close together
  }

  /* The kinds to ask for: null = the integration's default (from the device page). */
  _kindsParam() {
    const base = this._config.kinds;
    const chip = CHIPS.find((c) => c.key === this._chip) || CHIPS[0];
    if (chip.key === "all") return base;
    return (base || this._defaults || KINDS).filter((k) => chip.kinds.includes(k));
  }

  async _fetch(before) {
    const params = new URLSearchParams({ limit: String(this._config.max_rows) });
    const kinds = this._kindsParam();
    if (kinds) params.set("kinds", kinds.join(","));
    if (before) params.set("before", before);
    if (this._config.device_id) params.set("device_id", this._config.device_id);
    return this._hass.callApi("GET", `anjielo/activity?${params}`);
  }

  _oldest() {
    return Date.now() - this._config.days * 86400000;
  }

  async _reload() {
    if (!this._hass || !this._config) return;
    const seq = (this._seq = (this._seq || 0) + 1);
    this._loading = !this._lines.length;
    this._update();
    try {
      const res = await this._fetch(null);
      if (seq !== this._seq) return;
      this._defaults = res.default_kinds;
      this._take(res.lines, false);
      this._error = null;
    } catch (err) {
      if (seq !== this._seq) return;
      this._error = err && (err.message || err.body || String(err));
    }
    this._loading = false;
    this._update();
    // A line whose photo is still coming: look again when it should be there.
    clearTimeout(this._photoTimer);
    if (this._lines.some((l) => this._waitingPhoto(l))) {
      this._photoTimer = setTimeout(() => this._reload(), 10000);
    }
  }

  async _loadMore() {
    const last = this._lines[this._lines.length - 1];
    if (!last) return;
    const seq = this._seq;
    try {
      const res = await this._fetch(last.time);
      if (seq !== this._seq) return;
      this._take(res.lines, true);
    } catch (err) {
      this._error = err && (err.message || String(err));
    }
    this._update();
  }

  _take(lines, append) {
    const oldest = this._oldest();
    const recent = lines.filter((l) => Date.parse(l.time) >= oldest);
    this._lines = append ? this._lines.concat(recent) : recent;
    this._more = lines.length >= this._config.max_rows && recent.length === lines.length;
  }

  _waitingPhoto(line) {
    const wait = line.kind === "doorbell" ? DOORBELL_PHOTO_WAIT_MS : PHOTO_WAIT_MS;
    return (
      !line.photos.length &&
      line.kind !== "alert" &&
      Date.now() - Date.parse(line.last || line.time) < wait
    );
  }

  /* --- rendering ----------------------------------------------------------- */
  _render() {
    if (!this.shadowRoot) {
      this.attachShadow({ mode: "open" });
      this.shadowRoot.innerHTML = `
        <style>${STYLE}</style>
        <ha-card>
          <div class="head" id="head">
            <div class="title" id="title"></div>
            <div class="chips" id="chips"></div>
          </div>
          <div class="list" id="list"></div>
        </ha-card>
        <dialog class="viewer" id="viewer">
          <div class="bar">
            <span class="cap" id="cap"></span>
            <button id="prev">‹</button><button id="next">›</button>
            <button id="close"></button>
          </div>
          <img id="big" alt="">
        </dialog>`;
      const $ = (id) => this.shadowRoot.getElementById(id);
      $("chips").addEventListener("click", (ev) => {
        const b = ev.target.closest("[data-chip]");
        if (!b || b.dataset.chip === this._chip) return;
        this._chip = b.dataset.chip;
        saveChip(this._chip);
        this._lines = [];
        this._reload();
      });
      $("list").addEventListener("click", (ev) => {
        const day = ev.target.closest("[data-day]");
        if (day) {
          const d = day.dataset.day;
          if (!this._toggled.delete(d)) this._toggled.add(d);
          this._update();
          return;
        }
        const t = ev.target.closest("[data-line]");
        const sum = ev.target.closest("[data-summary]");
        if (!t && sum) {
          const d = sum.dataset.summary;
          if (!this._detOpen.delete(d)) this._detOpen.add(d);
          this._update();
        } else if (t) this._openViewer(t.dataset.line);
        else if (ev.target.closest("#more")) this._loadMore();
      });
      $("prev").addEventListener("click", () => this._step(-1));
      $("next").addEventListener("click", () => this._step(1));
      $("close").addEventListener("click", () => this._closeViewer());
      $("viewer").addEventListener("close", () => this._closeViewer()); // Escape
      this._swipe($("viewer"));
    }
    this._update();
  }

  _update() {
    if (!this.shadowRoot || !this._config) return;
    const L = this._labels;
    const $ = (id) => this.shadowRoot.getElementById(id);
    const title = this._config.title === undefined ? L.title : this._config.title;
    $("title").textContent = title || "";
    $("title").hidden = !title;

    // Chips: only the categories among the kinds the card shows.
    const base = this._config.kinds || this._defaults || KINDS;
    const chips = CHIPS.filter((c) => c.key === "all" || base.some((k) => c.kinds.includes(k)));
    if (!chips.some((c) => c.key === this._chip)) this._chip = "all";
    $("chips").innerHTML =
      chips.length > 2
        ? chips
            .map(
              (c) =>
                `<button class="chip ${c.key === this._chip ? "on" : ""}" data-chip="${c.key}">${esc(L[`chip_${c.key}`])}</button>`,
            )
            .join("")
        : "";
    $("head").hidden = !title && chips.length <= 2;

    let html = "";
    if (this._loading) html = `<div class="msg">${esc(L.loading)}</div>`;
    else if (this._error && !this._lines.length) html = `<div class="msg">${esc(L.error)}</div>`;
    else if (!this._lines.length)
      html = `<div class="msg">${esc(L.empty.replace("{days}", this._n(this._config.days)))}</div>`;
    else {
      // One group per day; today is open, the days before are folded (a tap on
      // the day opens or folds it).
      const groups = [];
      for (const line of this._lines) {
        const d = this._dayLabel(line.time);
        if (!groups.length || groups[groups.length - 1].day !== d)
          groups.push({ day: d, lines: [] });
        groups[groups.length - 1].lines.push(line);
      }
      groups.forEach((g, i) => {
        const open = (g.day === L.today) !== this._toggled.has(g.day);
        // the last day may go on past the loaded lines: "30+"
        const count = `${this._n(g.lines.length)}${i === groups.length - 1 && this._more ? "+" : ""}`;
        html +=
          `<button class="day ${open ? "" : "closed"}" data-day="${esc(g.day)}">` +
          `<ha-icon class="chev" icon="mdi:chevron-down"></ha-icon><span class="d">${esc(g.day)}</span>` +
          `<span class="c">${count}</span></button>`;
        if (!open) return;
        // "All": detections in a row (no other event between them) fold into
        // one summary line, in their place in time; a tap shows them just
        // below it, indented, a second tap folds them again.
        const fold = this._chip === "all";
        let run = [];
        const flush = () => {
          if (run.length > 1) {
            const key = run[run.length - 1].id; // the oldest: stays when new ones come
            const shown = this._detOpen.has(key);
            html += this._summaryRow(key, run, shown);
            if (shown) for (const l of run) html += this._row(l, true);
          } else if (run.length) html += this._row(run[0]);
          run = [];
        };
        for (const line of g.lines) {
          if (fold && line.kind === "motion") run.push(line);
          else {
            flush();
            html += this._row(line);
          }
        }
        flush();
      });
      if (this._more) html += `<button class="more" id="more">${esc(L.more)}</button>`;
    }
    $("list").innerHTML = html;
    $("close").textContent = "✕";
    $("close").title = L.close;
  }

  /* [label, icon] of a line. */
  _describe(line) {
    const L = this._labels;
    const kind = KINDS.includes(line.kind) ? line.kind : "alert";
    let label = L[kind];
    let icon = ICONS[kind];
    if (kind === "motion" && line.subtype === "human") {
      label = L.human;
      icon = ICONS.human;
    }
    if (kind === "alert" && line.subtype) {
      label = L.alert_with.replace("{subtype}", L[`alert_${line.subtype}`] || line.subtype);
    }
    if ((kind === "gate" || kind === "lock") && line.source === "home_assistant") {
      label = L.from_ha.replace("{label}", label);
    }
    if (line.count > 1) label += ` ×${this._n(line.count)}`;
    return [label, icon];
  }

  _row(line, sub = false) {
    const L = this._labels;
    const kind = KINDS.includes(line.kind) ? line.kind : "alert";
    const [label, icon] = this._describe(line);
    const p = line.photos[0];
    const right = p
      ? `<button class="thumb" data-line="${esc(line.id)}"><img loading="lazy" alt="" src="${esc(p.thumb)}">${
          line.photos.length > 1 ? `<span class="n">${this._n(line.photos.length)}</span>` : ""
        }</button>`
      : `<div class="nophoto">${this._waitingPhoto(line) ? esc(L.photo_pending) : ""}</div>`;
    return `<div class="row ${kind}${sub ? " sub" : ""}">
        <div class="icon"><ha-icon icon="${icon}"></ha-icon></div>
        <div class="text"><span class="time" title="${esc(this._time(line.time, true))}">${esc(this._time(line.time))}</span><span class="label">${esc(label)}</span></div>
        ${right}
      </div>`;
  }

  /* Detections in a row in one line: "11:51 Person ×11" (the time and photo of
     the latest, the time of the first in the tooltip), "Detections ×n" when
     they are not all persons. */
  _summaryRow(key, motion, shown) {
    const L = this._labels;
    const latest = motion[0]; // newest first
    const human = motion.every((l) => l.subtype === "human");
    const count = motion.reduce((n, l) => n + (l.count || 1), 0);
    const p = motion.find((l) => l.photos.length);
    const thumb = p
      ? `<button class="thumb" data-line="${esc(p.id)}"><img loading="lazy" alt="" src="${esc(p.photos[0].thumb)}"></button>`
      : `<div class="nophoto"></div>`;
    const span = `${this._time(motion[motion.length - 1].time)} – ${this._time(latest.time)}`;
    return `<div class="row motion summary" data-summary="${esc(key)}">
        <div class="icon"><ha-icon icon="${human ? ICONS.human : ICONS.motion}"></ha-icon></div>
        <div class="text"><span class="time" title="${esc(span)}">${esc(this._time(latest.time))}</span><span class="label">${esc(human ? L.human : L.chip_detections)} ×${this._n(count)}</span><ha-icon class="chev${shown ? " up" : ""}" icon="mdi:chevron-down"></ha-icon></div>
        ${thumb}
      </div>`;
  }

  /* The list shows the hours and minutes; the tooltip and the full screen
     photo add the seconds. "9:39 AM" on a 12-hour clock, "09:39" on 24. */
  _time(iso, seconds = false) {
    return formatTime(this._hass, iso, { seconds });
  }

  _dayLabel(iso) {
    const L = this._labels;
    const diff = dayNumber(this._hass, new Date()) - dayNumber(this._hass, iso);
    if (diff === 0) return L.today;
    if (diff === 1) return L.yesterday;
    return formatDayLabel(this._hass, iso);
  }

  /* --- full screen photo --------------------------------------------------- */
  _openViewer(lineId) {
    const photos = [];
    for (const line of this._lines) {
      line.photos.forEach((p, i) =>
        photos.push({ url: p.url, time: p.time || line.time, line, n: i + 1 }),
      );
    }
    const index = photos.findIndex((p) => p.line.id === lineId);
    if (index < 0) return;
    this._viewer = { photos, index };
    const dialog = this.shadowRoot.getElementById("viewer");
    if (!dialog.open) dialog.showModal();
    document.addEventListener("keydown", this._onKey);
    this._showPhoto();
  }

  _closeViewer() {
    this._viewer = null;
    document.removeEventListener("keydown", this._onKey);
    const v = this.shadowRoot && this.shadowRoot.getElementById("viewer");
    if (v && v.open) v.close();
  }

  _step(delta) {
    const v = this._viewer;
    if (!v) return;
    const i = v.index + delta;
    if (i < 0 || i >= v.photos.length) return;
    v.index = i;
    this._showPhoto();
  }

  _showPhoto() {
    const v = this._viewer;
    const $ = (id) => this.shadowRoot.getElementById(id);
    const { url, time, line, n } = v.photos[v.index];
    $("big").src = url;
    const [label] = this._describe(line);
    // each photo's own time; "2/5" = its place among the photos of its line
    const of = line.photos.length > 1 ? ` · ${this._n(n)}/${this._n(line.photos.length)}` : "";
    $("cap").textContent = `${label} · ${this._dayLabel(time)} ${this._time(time, true)}${of}`;
    // newest first: "‹" goes to the newer photo, "›" to the older one
    $("prev").disabled = v.index === 0;
    $("next").disabled = v.index === v.photos.length - 1;
  }

  _viewerKey(ev) {
    if (ev.key === "ArrowLeft") this._step(-1);
    else if (ev.key === "ArrowRight") this._step(1);
  }

  _swipe(el) {
    let x0 = null;
    el.addEventListener("pointerdown", (ev) => {
      x0 = ev.clientX;
    });
    el.addEventListener("pointerup", (ev) => {
      if (x0 === null) return;
      const dx = ev.clientX - x0;
      x0 = null;
      if (Math.abs(dx) > 50) this._step(dx > 0 ? -1 : 1);
    });
  }
}

if (!customElements.get("anjielo-activity-card")) {
  customElements.define("anjielo-activity-card", AnjieloActivityCard);
  window.customCards = window.customCards || [];
  window.customCards.push({
    type: "anjielo-activity-card",
    name: texts(document.documentElement.lang).card_name,
    description: texts(document.documentElement.lang).card_description,
  });
  console.info(`anjielo-activity-card ${VERSION}`);
}
