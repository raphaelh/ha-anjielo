/*
 * Anjielo zone card: draws the intercom's motion detection zones (1 to 4, 8
 * handles each) over a picture taken from the live stream, like the "activity
 * area" screen of the Smart Life app.
 *
 * Served by the integration with the other cards. The picture comes from
 * GET /api/anjielo/snapshot (taken now; opening the stream also makes the
 * intercom send its current zones, so the "Detection zone" sensor is read
 * again). Saving calls the anjielo.set_detection_zones service, which waits
 * for the intercom's confirmation and returns the zones it kept (it rounds
 * some x by 1).
 *
 *   type: custom:anjielo-zone-card
 *   entity: sensor.…_detection_zone   # optional: the intercom's "Detection zone" sensor (first by default)
 *   switch: switch.…_motion_zone      # optional: its "Motion zone" switch
 *   image: image.…_motion_photo       # optional: picture shown when no live picture can be taken
 *   title: Detection zones            # optional: a header ("" for none)
 */

const VERSION = "0.1.0";

// Times and numbers in the formats of the user's profile (shared by the cards).
const { formatNumber, formatTime, language } = await import(
  `./anjielo-locale.js${new URL(import.meta.url).search}`
);

const MAX_ZONES = 4;
// New zone: Smart Life's default rectangle (corners and middles, clockwise from top-left).
const DEFAULT_ZONE = [40, 30, 50, 30, 60, 30, 60, 50, 60, 70, 50, 70, 40, 70, 40, 50];
const COLORS = ["#ff9800", "#03a9f4", "#8bc34a", "#e91e63"];

export const TRANSLATIONS = {
  en: {
    card_name: "Anjielo detection zones",
    card_description: "Draw the intercom's motion detection zones over a live picture.",
    title: "Detection zones",
    zone: "Zone {n}",
    add: "Add a zone",
    delete: "Delete",
    cancel: "Cancel",
    save: "Save",
    refresh: "Refresh",
    switch: "Filter motion by zone",
    switch_off: "Zones are ignored while this is off.",
    loading: "Taking a picture…",
    live: "Picture taken at {time}",
    fallback: "Live picture unavailable: last motion photo shown.",
    no_picture: "No picture available.",
    unknown:
      "The intercom has not sent its current zones yet: Refresh reads them (the intercom must be online).",
    saving: "Saving…",
    saved: "Saved: the intercom confirmed the zones.",
    rounded: "Saved: the intercom slightly adjusted some points.",
    error: "Not saved: {error}",
    no_entity: "No Anjielo detection zone sensor found.",
    editor_entity: "Detection zone sensor",
    editor_switch: "Motion zone switch",
    editor_image: "Picture shown without a live picture",
    editor_title: "Title",
  },
  fr: {
    card_name: "Zones de détection Anjielo",
    card_description:
      "Dessiner les zones de détection de mouvement de l'interphone sur une photo en direct.",
    title: "Zones de détection",
    zone: "Zone {n}",
    add: "Ajouter une zone",
    delete: "Supprimer",
    cancel: "Annuler",
    save: "Enregistrer",
    refresh: "Actualiser",
    switch: "Filtrer les mouvements par zone",
    switch_off: "Les zones sont ignorées tant que c'est désactivé.",
    loading: "Prise de la photo…",
    live: "Photo prise à {time}",
    fallback: "Photo en direct indisponible : dernière photo de mouvement affichée.",
    no_picture: "Aucune image disponible.",
    unknown:
      "L'interphone n'a pas encore envoyé ses zones actuelles : « Actualiser » les relit (l'interphone doit être en ligne).",
    saving: "Enregistrement…",
    saved: "Enregistré : l'interphone a confirmé les zones.",
    rounded: "Enregistré : l'interphone a légèrement ajusté certains points.",
    error: "Non enregistré : {error}",
    no_entity: "Aucun capteur de zone de détection Anjielo trouvé.",
    editor_entity: "Capteur de zone de détection",
    editor_switch: "Interrupteur de zone de mouvement",
    editor_image: "Image affichée sans photo en direct",
    editor_title: "Titre",
  },
};

function texts(language) {
  const lang = String(language || "en")
    .toLowerCase()
    .split(/[-_]/)[0];
  return { ...TRANSLATIONS.en, ...(TRANSLATIONS[lang] || {}) };
}

function fmt(s, vars) {
  return String(s).replace(/\{(\w+)\}/g, (_, k) => (k in vars ? vars[k] : ""));
}

/* The zones of the sensor's "zones" attribute as lists of 16 integers, or
   null when the attribute is not there (zones not read yet). */
function zonesFromState(state) {
  if (!state || state.state === "unavailable" || state.state === "unknown") return null;
  const zones = state.attributes && state.attributes.zones;
  if (!Array.isArray(zones)) return null;
  return zones
    .map((z) => (z && Array.isArray(z.points) ? z.points.map((v) => Math.round(Number(v))) : null))
    .filter((p) => p && p.length === 16 && p.every((v) => v >= 0 && v <= 100));
}

const sameZones = (a, b) => JSON.stringify(a) === JSON.stringify(b);

const STYLE = `
  :host { display: block; }
  ha-card { padding: 12px 16px 16px; }
  .title { font-size: 1.2em; font-weight: 500; margin: 4px 0 10px; }
  .title:empty { display: none; }
  /* Margin around the picture: the handles on its edges stay whole and easy to grab. */
  .frame { padding: 12px; background: #222; border-radius: 8px; }
  .stage { position: relative; width: 100%; aspect-ratio: 16 / 9; touch-action: none; user-select: none; }
  .stage img { position: absolute; inset: 0; width: 100%; height: 100%; object-fit: fill;
    pointer-events: none; -webkit-user-drag: none; }
  .stage svg { position: absolute; inset: 0; width: 100%; height: 100%; }
  .stage polygon { stroke-width: 2; vector-effect: non-scaling-stroke; fill-opacity: 0.18; cursor: pointer; }
  .stage polygon.sel { fill-opacity: 0.3; stroke-width: 3; }
  .handle { position: absolute; width: 22px; height: 22px; margin: -11px 0 0 -11px; border-radius: 50%;
    background: #fff; border: 3px solid var(--c); box-sizing: border-box; cursor: grab; touch-action: none; }
  .handle:active { cursor: grabbing; }
  .empty { position: absolute; inset: 0; display: flex; pointer-events: none; align-items: center; justify-content: center;
    color: #ccc; font-size: 0.9em; text-align: center; padding: 16px; }
  .note { font-size: 0.85em; color: var(--secondary-text-color); margin-top: 6px; min-height: 1.2em; }
  .msg { font-size: 0.9em; margin-top: 8px; }
  .msg.error { color: var(--error-color, #db4437); }
  .msg.warn { color: var(--warning-color, #ffa600); }
  .row { display: flex; flex-wrap: wrap; gap: 8px; align-items: center; margin-top: 10px; }
  .tabs button.tab { border-bottom: 3px solid transparent; }
  .tabs button.tab.sel { border-bottom-color: var(--c); font-weight: 600; }
  button { font: inherit; padding: 6px 12px; border-radius: 6px; cursor: pointer;
    border: 1px solid var(--divider-color, #ccc); background: var(--card-background-color, #fff);
    color: var(--primary-text-color); }
  button:disabled { opacity: 0.45; cursor: default; }
  button.primary { background: var(--primary-color); color: var(--text-primary-color, #fff); border-color: transparent; }
  .spacer { flex: 1; }
  label.switch { display: flex; gap: 8px; align-items: center; margin-top: 12px; cursor: pointer; }
  .hint { font-size: 0.85em; color: var(--secondary-text-color); }
`;

class AnjieloZoneCard extends HTMLElement {
  constructor() {
    super();
    this._zones = null; // draft: lists of 16 integers (null: not read yet)
    this._read = null; // zones last read from the sensor
    this._dirty = false;
    this._sel = 0;
    this._picture = null; // { url, live, time }
    this._loading = false;
    this._busy = false;
    this._msg = null; // { text, kind }
    this._drag = null; // index of the handle being moved
  }

  static getStubConfig() {
    return {};
  }

  static getConfigForm() {
    const T = texts(document.documentElement.lang);
    return {
      schema: [
        { name: "entity", selector: { entity: { integration: "anjielo", domain: "sensor" } } },
        { name: "switch", selector: { entity: { integration: "anjielo", domain: "switch" } } },
        { name: "image", selector: { entity: { integration: "anjielo", domain: "image" } } },
        { name: "title", selector: { text: {} } },
      ],
      computeLabel: (s) => T[`editor_${s.name}`],
    };
  }

  setConfig(config) {
    const c = config || {};
    this._config = {
      entity: c.entity || null,
      switch: c.switch || null,
      image: c.image || null,
      title: c.title,
    };
    this._render();
  }

  getCardSize() {
    return 8;
  }

  getGridOptions() {
    return { columns: 12, min_columns: 6, rows: "auto" };
  }

  get _T() {
    return texts(language(this._hass));
  }

  set hass(hass) {
    const first = !this._hass;
    this._hass = hass;
    this._findEntities();
    this._syncFromSensor();
    if (first && this._config) this._refresh();
    this._update();
  }

  disconnectedCallback() {
    if (this._picture && this._picture.live) URL.revokeObjectURL(this._picture.url);
    this._picture = null;
  }

  connectedCallback() {
    if (this._hass && this._config && !this._picture && !this._loading) this._refresh();
  }

  /* --- entities ------------------------------------------------------------ */
  _findEntities() {
    const h = this._hass;
    const ents = Object.values(h.entities || {});
    const sensor = this._config.entity
      ? ents.find((e) => e.entity_id === this._config.entity) || { entity_id: this._config.entity }
      : ents.find((e) => e.platform === "anjielo" && e.translation_key === "detection_zone");
    this._sensor = sensor ? sensor.entity_id : null;
    const sibling = (domain, key) =>
      sensor &&
      Object.values(ents).find(
        (e) =>
          e.device_id === sensor.device_id &&
          e.platform === "anjielo" &&
          e.translation_key === key &&
          e.entity_id.startsWith(domain + "."),
      );
    const sw = this._config.switch || (sibling("switch", "motion_zone") || {}).entity_id;
    const img = this._config.image || (sibling("image", "motion_photo") || {}).entity_id;
    this._switch = sw || null;
    this._image = img || null;
  }

  _syncFromSensor() {
    const read = this._sensor ? zonesFromState(this._hass.states[this._sensor]) : null;
    if (sameZones(read, this._read)) return;
    this._read = read;
    if (this._dirty || this._busy) return; // never overwrite a draft
    this._resetDraft();
  }

  _resetDraft() {
    if (this._read === null) {
      this._zones = null;
    } else {
      // No zone at all ([]): start from the default rectangle.
      this._zones = this._read.length ? this._read.map((z) => z.slice()) : [DEFAULT_ZONE.slice()];
    }
    this._dirty = false;
    this._sel = Math.min(this._sel, Math.max(0, (this._zones || [1]).length - 1));
  }

  /* --- picture ------------------------------------------------------------- */
  async _refresh() {
    if (this._loading || !this._hass) return;
    this._loading = true;
    this._update();
    const q = this._sensor ? `?entity_id=${encodeURIComponent(this._sensor)}` : "";
    let picture = null;
    try {
      const resp = await this._hass.fetchWithAuth(`/api/anjielo/snapshot${q}`);
      if (resp.ok) {
        const blob = await resp.blob();
        picture = { url: URL.createObjectURL(blob), live: true, time: new Date() };
      }
    } catch (err) {
      console.warn("anjielo-zone-card: snapshot", err);
    }
    if (!picture) {
      const st = this._image && this._hass.states[this._image];
      const url = st && st.attributes && st.attributes.entity_picture;
      if (url) picture = { url, live: false };
    }
    if (this._picture && this._picture.live) URL.revokeObjectURL(this._picture.url);
    this._picture = picture;
    this._loading = false;
    this._update();
  }

  /* --- editing ------------------------------------------------------------- */
  _edit(fn) {
    fn();
    this._dirty = true;
    this._msg = null;
    this._update();
  }

  _add() {
    if (!this._zones || this._zones.length >= MAX_ZONES) return;
    this._edit(() => {
      this._zones.push(DEFAULT_ZONE.slice());
      this._sel = this._zones.length - 1;
    });
  }

  _delete() {
    if (!this._zones || this._sel === 0) return; // zone 1 stays, as in Smart Life
    this._edit(() => {
      this._zones.splice(this._sel, 1);
      this._sel = Math.min(this._sel, this._zones.length - 1);
    });
  }

  _cancel() {
    this._resetDraft();
    this._msg = null;
    this._update();
  }

  async _save() {
    if (!this._zones || !this._dirty || this._busy || this._read === null) return;
    const sent = this._zones.map((z) => z.slice());
    this._busy = true;
    this._msg = { text: this._T.saving };
    this._update();
    try {
      const data = { zones: sent.map((points) => ({ points })) };
      if (this._sensor) data.entity_id = this._sensor;
      const res = await this._hass.callService(
        "anjielo",
        "set_detection_zones",
        data,
        undefined,
        false,
        true,
      );
      const kept = zonesFromState({
        state: "ok",
        attributes: { zones: (res && res.response && res.response.zones) || [] },
      });
      this._read = kept;
      this._resetDraft();
      this._msg = sameZones(kept, sent)
        ? { text: this._T.saved }
        : { text: this._T.rounded, kind: "warn" };
    } catch (err) {
      this._msg = {
        text: fmt(this._T.error, { error: (err && err.message) || err }),
        kind: "error",
      };
    }
    this._busy = false;
    this._update();
  }

  _toggleSwitch() {
    if (!this._switch) return;
    const on = this._hass.states[this._switch] && this._hass.states[this._switch].state === "on";
    this._hass.callService("switch", on ? "turn_off" : "turn_on", { entity_id: this._switch });
  }

  _point(ev) {
    const r = this.shadowRoot.getElementById("stage").getBoundingClientRect();
    const clamp = (v) => Math.max(0, Math.min(100, Math.round(v)));
    return [
      clamp(((ev.clientX - r.left) / r.width) * 100),
      clamp(((ev.clientY - r.top) / r.height) * 100),
    ];
  }

  /* --- rendering ----------------------------------------------------------- */
  _render() {
    if (this.shadowRoot) return;
    this.attachShadow({ mode: "open" });
    this.shadowRoot.innerHTML = `
      <style>${STYLE}</style>
      <ha-card>
        <div class="title" id="title"></div>
        <div class="frame"><div class="stage" id="stage">
          <img id="img" alt="">
          <svg id="svg" viewBox="0 0 100 100" preserveAspectRatio="none"></svg>
          <div id="handles"></div>
          <div class="empty" id="empty"></div>
        </div></div>
        <div class="note" id="note"></div>
        <div class="row tabs" id="tabs"></div>
        <div class="row">
          <button id="refresh"></button>
          <span class="spacer"></span>
          <button id="cancel"></button>
          <button id="save" class="primary"></button>
        </div>
        <div class="msg" id="msg"></div>
        <label class="switch" id="switchrow"><input type="checkbox" id="switch"><span id="switchlabel"></span></label>
        <div class="hint" id="switchhint"></div>
      </ha-card>`;
    const $ = (id) => this.shadowRoot.getElementById(id);
    $("refresh").addEventListener("click", () => this._refresh());
    $("cancel").addEventListener("click", () => this._cancel());
    $("save").addEventListener("click", () => this._save());
    $("switch").addEventListener("click", (ev) => {
      ev.preventDefault();
      this._toggleSwitch();
    });
    $("tabs").addEventListener("click", (ev) => {
      const b = ev.target.closest("button");
      if (!b) return;
      if (b.dataset.action === "add") this._add();
      else if (b.dataset.action === "delete") this._delete();
      else if (b.dataset.zone) {
        this._sel = Number(b.dataset.zone);
        this._update();
      }
    });
    $("svg").addEventListener("click", (ev) => {
      const zone = ev.target.dataset && ev.target.dataset.zone;
      if (zone !== undefined && this._drag === null) {
        this._sel = Number(zone);
        this._update();
      }
    });
    const stage = $("stage");
    stage.addEventListener("pointerdown", (ev) => {
      const idx = ev.target.dataset && ev.target.dataset.handle;
      if (idx === undefined || this._busy) return;
      ev.preventDefault();
      this._drag = Number(idx);
      stage.setPointerCapture(ev.pointerId);
    });
    stage.addEventListener("pointermove", (ev) => {
      if (this._drag === null) return;
      const [x, y] = this._point(ev);
      const z = this._zones[this._sel];
      if (z[2 * this._drag] === x && z[2 * this._drag + 1] === y) return;
      this._edit(() => {
        z[2 * this._drag] = x;
        z[2 * this._drag + 1] = y;
      });
    });
    const end = (ev) => {
      if (this._drag === null) return;
      this._drag = null;
      if (stage.hasPointerCapture(ev.pointerId)) stage.releasePointerCapture(ev.pointerId);
    };
    stage.addEventListener("pointerup", end);
    stage.addEventListener("pointercancel", end);
    this._update();
  }

  _update() {
    const root = this.shadowRoot;
    if (!root || !this._config) return;
    const T = this._T;
    const $ = (id) => root.getElementById(id);
    $("title").textContent = this._config.title !== undefined ? this._config.title : T.title;

    if (this._hass && !this._sensor) {
      $("empty").textContent = T.no_entity;
      return;
    }

    // Picture
    const img = $("img");
    const pic = this._picture;
    if (pic && img.getAttribute("src") !== pic.url) img.setAttribute("src", pic.url);
    img.style.display = pic ? "" : "none";
    $("empty").textContent = this._loading && !pic ? T.loading : pic ? "" : T.no_picture;
    $("note").textContent = this._loading
      ? T.loading
      : pic && pic.live
        ? fmt(T.live, { time: formatTime(this._hass, pic.time, { seconds: true }) })
        : pic
          ? T.fallback
          : "";

    // Zones
    const zones = this._zones || [];
    $("svg").innerHTML = zones
      .map((z, i) => {
        const pts = [];
        for (let k = 0; k < 16; k += 2) pts.push(`${z[k]},${z[k + 1]}`);
        const c = COLORS[i % COLORS.length];
        return `<polygon data-zone="${i}" class="${i === this._sel ? "sel" : ""}" points="${pts.join(" ")}"
          stroke="${c}" fill="${c}"></polygon>`;
      })
      .join("");
    const sel = zones[this._sel];
    const color = COLORS[this._sel % COLORS.length];
    let handles = "";
    if (sel && !this._busy) {
      for (let k = 0; k < 8; k++) {
        handles += `<div class="handle" data-handle="${k}"
          style="left:${sel[2 * k]}%;top:${sel[2 * k + 1]}%;--c:${color}"></div>`;
      }
    }
    $("handles").innerHTML = handles;

    // Tabs
    const known = this._zones !== null;
    $("tabs").innerHTML = known
      ? zones
          .map(
            (_, i) => `<button class="tab ${i === this._sel ? "sel" : ""}" data-zone="${i}"
            style="--c:${COLORS[i % COLORS.length]}">${fmt(T.zone, { n: formatNumber(this._hass, i + 1) })}</button>`,
          )
          .join("") +
        `<button data-action="add" title="${T.add}" ${zones.length >= MAX_ZONES || this._busy ? "disabled" : ""}>+</button>` +
        (this._sel > 0
          ? `<button data-action="delete" ${this._busy ? "disabled" : ""}>${T.delete}</button>`
          : "")
      : "";

    // Buttons and messages
    $("refresh").textContent = T.refresh;
    $("refresh").disabled = this._loading;
    $("cancel").textContent = T.cancel;
    $("cancel").disabled = !this._dirty || this._busy;
    $("save").textContent = T.save;
    $("save").disabled = !known || this._read === null || !this._dirty || this._busy;
    const msg = known ? this._msg : { text: T.unknown, kind: "warn" };
    $("msg").textContent = msg ? msg.text : "";
    $("msg").className = `msg ${(msg && msg.kind) || ""}`;

    // "Motion zone" switch
    const sw = this._switch && this._hass && this._hass.states[this._switch];
    $("switchrow").style.display = sw ? "" : "none";
    $("switchhint").style.display = sw && sw.state !== "on" ? "" : "none";
    if (sw) {
      $("switch").checked = sw.state === "on";
      $("switch").disabled = sw.state === "unavailable";
      $("switchlabel").textContent = T.switch;
      $("switchhint").textContent = T.switch_off;
    }
  }
}

if (!customElements.get("anjielo-zone-card")) {
  customElements.define("anjielo-zone-card", AnjieloZoneCard);
  window.customCards = window.customCards || [];
  window.customCards.push({
    type: "anjielo-zone-card",
    name: texts(document.documentElement.lang).card_name,
    description: texts(document.documentElement.lang).card_description,
  });
  console.info(`anjielo-zone-card ${VERSION}`);
}
