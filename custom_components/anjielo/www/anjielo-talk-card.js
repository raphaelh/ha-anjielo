/*
 * Anjielo intercom card: live video, with "Talk" and the open buttons under it.
 *
 * One WebRTC session, opened with the card, through Home Assistant's own WebRTC
 * path (camera/webrtc/* websocket commands, served by HA's built-in go2rtc), on
 * the integration's "Talk" camera: the bridge's push-to-talk stream (video,
 * sound and a backchannel for the microphone).
 *
 * "Talk" only attaches the phone's microphone to that running session; "Stop"
 * detaches it. The bridge opens the call on the intercom (start-talk: you hear
 * the gate, your voice goes to its speaker) when voice arrives on the
 * backchannel, and closes it after a short silence. Nothing is negotiated when
 * talk starts or stops, so it is immediate even on a mobile link, and the
 * picture never stops.
 *
 * Browsers give the microphone to secure pages only: open Home Assistant over
 * HTTPS (the companion app included).
 *
 * The live video is opened on demand (it holds the intercom's single media
 * session): the card shows the latest event photo with a "Live" button, and
 * goes live by itself when the page is opened with "?live=1" in its address
 * (the doorbell notification's link), when the doorbell rang less than two
 * minutes ago, or when it rings while the card is on screen. While live, the
 * card renews a viewer lease on the bridge (anjielo/viewer) as long as its
 * pictures are painted on a visible screen: a phone locked on the dashboard
 * paints nothing, the lease runs out and the bridge closes the stream.
 *
 * Offline (the integration's "Connection" sensor): no stream is asked for, the
 * card says "Intercom offline since 06:58" (or "Anjielo Bridge unreachable")
 * over the photo. Asked to go live meanwhile, it asks the bridge to try the
 * intercom now, and goes live by itself once it is back (within idle_timeout).
 *
 *   type: custom:anjielo-talk-card
 *   talk_entity: camera.intercom_talk_card_stream_hd  # video, sound, microphone
 *   sd_entity: camera.intercom_talk_card_stream_sd # optional: the same in SD (slow links)
 *   quality_entity: select.intercom_talk_card_video_quality  # optional: the integration's HD/SD setting
 *   (sd_entity and quality_entity are found on talk_entity's device when not given;
 *    the card follows the setting, changed in the integration, with its upload test)
 *   entity: camera.intercom            # optional: video only, used without talk_entity
 *   open_buttons: [gate, lock]         # optional: open buttons under the video, among
 *                                      # gate and lock (found on talk_entity's device).
 *                                      # Default: those not hidden on the device page
 *                                      # (hide "Open lock" there and the card drops it).
 *                                      # Also in the card editor.
 *   start: photo                       # optional: what the card shows when it opens:
 *                                      # photo (default) = the latest event photo and a
 *                                      # "Live" button, the intercom is not touched;
 *                                      # live = the live video at once
 *   idle_timeout: 180                  # optional: seconds of live video without a touch
 *                                      # before going back to the photo; 0 = never.
 *                                      # Default 180. Never during a call
 *   debug: true                        # optional: connection steps, timings and the
 *                                      # WebRTC detail of a failure, under the buttons
 *                                      # (otherwise the detail is only in the console)
 *   labels:                            # optional, to override the texts (by default in
 *                                      # Home Assistant's language: English or French)
 *     talk: Talk
 *     stop: Stop
 *     sound_on: Sound on
 *     connecting: Connecting…
 *     no_microphone: "No microphone: listening only"
 *     needs_https: "The microphone needs HTTPS: open Home Assistant at its https address"
 *     open_gate: Open gate
 *     open_lock: Open door
 *     confirm: Tap again to open    # an open button asks for a second tap
 */

const VERSION = "0.1.0";

// Dates and times in the formats of the user's profile (shared by the cards).
const { dayNumber, formatShortDate, formatTime, language } = await import(
  `./anjielo-locale.js${new URL(import.meta.url).search}`
);

/* Texts per language (Home Assistant's), English for the others. */
export const TRANSLATIONS = {
  en: {
    error_talk_entity: "talk_entity: the Anjielo Talk camera is required",
    card_name: "Anjielo intercom",
    card_description:
      "Live video with a Talk button (sound and microphone, needs HTTPS) and open gate / door buttons.",
    talk: "Talk",
    stop: "Stop",
    sound_on: "Sound on",
    connecting: "Connecting…",
    no_microphone: "No microphone: listening only",
    needs_https: "The microphone needs HTTPS: open Home Assistant at its https address",
    open_gate: "Open gate",
    open_lock: "Open door",
    confirm: "Tap again to open",
    connection_failed: "Video unavailable",
    offline: "Intercom offline",
    offline_since: "Intercom offline since {time}",
    bridge_unreachable: "Anjielo Bridge unreachable",
    no_picture: "Video interrupted",
    live: "Live",
    doorbell_photo: "Doorbell",
    motion_photo: "Motion",
    alert_photo: "Alert",
    editor_talk_entity: "Talk camera",
    editor_open_buttons: "Open buttons",
    editor_open_buttons_help:
      "Shown under the video, each opens on a second tap. None ticked: those not hidden on the device page",
  },
  fr: {
    error_talk_entity: "talk_entity : la caméra Talk Anjielo est requise",
    card_name: "Interphone Anjielo",
    card_description:
      "Vidéo en direct avec un bouton Parler (son et micro, HTTPS requis) et des boutons d'ouverture portail / porte.",
    talk: "Parler",
    stop: "Raccrocher",
    sound_on: "Activer le son",
    connecting: "Connexion…",
    no_microphone: "Pas de micro : écoute seulement",
    needs_https: "Le micro demande HTTPS : ouvrez Home Assistant à son adresse https",
    open_gate: "Ouvrir le portail",
    open_lock: "Ouvrir la porte",
    confirm: "Touchez encore pour ouvrir",
    connection_failed: "Vidéo indisponible",
    offline: "Interphone hors ligne",
    offline_since: "Interphone hors ligne depuis {time}",
    bridge_unreachable: "Bridge Anjielo injoignable",
    no_picture: "Vidéo interrompue",
    live: "Direct",
    doorbell_photo: "Sonnette",
    motion_photo: "Détection",
    alert_photo: "Alerte",
    editor_talk_entity: "Caméra Talk",
    editor_open_buttons: "Boutons d'ouverture",
    editor_open_buttons_help:
      "Affichés sous la vidéo, chacun ouvre au second appui. Aucun coché : ceux qui ne sont pas masqués sur la page de l'appareil",
  },
};

/* Texts in a language ("fr", "fr-FR"…), English when it is not translated. */
function texts(language) {
  const lang = String(language || "en")
    .toLowerCase()
    .split(/[-_]/)[0];
  return { ...TRANSLATIONS.en, ...(TRANSLATIONS[lang] || {}) };
}

/* Open buttons the card can show: the integration's button entities. */
const OPEN_BUTTONS = [
  { key: "gate", translation_key: "open_gate", icon: "mdi:gate-open" },
  { key: "lock", translation_key: "open_lock", icon: "mdi:lock-open-variant" },
];
const CONFIRM_MS = 4000;
/* Viewing without a touch pauses after this (idle_timeout): a phone left on the
 * dashboard, screen locked, does not always tell the page it is hidden, and an
 * open view holds the intercom's media session. */
const IDLE_TIMEOUT_S = 180;
/* Viewer lease (bridge): its length, how often it is renewed, and how long
 * without a painted picture before the card stops renewing it. */
const LEASE_S = 60;
const LEASE_RENEW_MS = 20000;
const PAINTED_MS = 10000;
/* Live, connected, but no picture painted for this long: back to the photo. */
const NO_PICTURE_MS = 30000;
/* Offline while asked to go live: ask the bridge to try the intercom now
 * (its Wi-Fi may just be back) at most this often. */
const WAKE_MS = 20000;
/* A ring this recent opens the card live. */
const RECENT_RING_MS = 120000;

function viewerId() {
  try {
    return crypto.randomUUID();
  } catch (_) {
    return Math.random().toString(36).slice(2) + Date.now().toString(36);
  }
}

/* WebRTC client configuration per camera, fetched once per page. */
const clientConfigs = new Map();
function clientConfig(hass, entity) {
  if (!clientConfigs.has(entity)) {
    const p = hass
      .callWS({ type: "camera/webrtc/get_client_config", entity_id: entity })
      .catch((err) => {
        clientConfigs.delete(entity); // retry next time
        throw err;
      });
    clientConfigs.set(entity, p);
  }
  return clientConfigs.get(entity);
}

/* One WebRTC session with a camera entity through Home Assistant. */
class HaWebRTC {
  constructor(hass, entity, { talk, onTrack, onState, onError, onNote }) {
    this.hass = hass;
    this.entity = entity;
    this.talk = talk; // offer a microphone track (sendrecv audio)
    this.onTrack = onTrack;
    this.onState = onState;
    this.onError = onError;
    this.onNote = onNote || (() => {});
    this.closed = false;
    this.session = null;
    this.pending = [];
    this.unsub = null;
    this.pc = null;
    this.audio = null; // the sendrecv audio transceiver (talk)
    this.micTrack = null;
    this.t0 = Date.now();
    this.history = [];
  }

  note(what) {
    this.history.push(`${what}@${((Date.now() - this.t0) / 1000).toFixed(1)}s`);
    this.onNote(this);
  }

  /* Attach (track) or detach (null) the microphone: no renegotiation. */
  setMic(track) {
    this.micTrack = track;
    if (this.audio) {
      this.audio.sender
        .replaceTrack(track)
        .catch((err) => this.onError(err.message || String(err)));
    }
    this.note(track ? "mic:on" : "mic:off");
  }

  /* Short text for a failure report: state history and the candidate pair in use. */
  async diagnose() {
    const pc = this.pc;
    let pair = "no pair";
    if (pc) {
      try {
        const st = await pc.getStats();
        st.forEach((r) => {
          if (r.type === "candidate-pair" && r.nominated) {
            const l = st.get(r.localCandidateId);
            const m = st.get(r.remoteCandidateId);
            pair = `${l ? l.candidateType + "/" + l.protocol : "?"} -> ${m ? (m.address || m.ip) + ":" + m.port + "/" + m.protocol : "?"} (${r.state})`;
          }
        });
      } catch {
        /* no stats from this browser: the history alone */
      }
    }
    return `${this.history.join(" ")} | ${pair}`;
  }

  async open() {
    const client = await clientConfig(this.hass, this.entity);
    if (this.closed) return;
    const pc = new RTCPeerConnection(client.configuration || {});
    this.pc = pc;
    pc.addTransceiver("video", { direction: "recvonly" });
    if (this.talk) {
      // sendrecv: the gate's sound comes in on it; the microphone goes out on it
      // once attached (replaceTrack), without a new negotiation.
      this.audio = pc.addTransceiver(this.micTrack || "audio", { direction: "sendrecv" });
    }
    pc.ontrack = (ev) => this.onTrack(ev.track);
    pc.onicegatheringstatechange = () => this.note(`gather:${pc.iceGatheringState}`);
    pc.onicecandidate = (ev) => {
      if (!ev.candidate || this.closed) return;
      const c = {
        candidate: ev.candidate.candidate,
        sdpMid: ev.candidate.sdpMid,
        sdpMLineIndex: ev.candidate.sdpMLineIndex,
      };
      if (this.session) this.sendCandidate(c);
      else this.pending.push(c);
    };
    pc.oniceconnectionstatechange = () => this.note(`ice:${pc.iceConnectionState}`);
    pc.onconnectionstatechange = () => {
      this.note(`pc:${pc.connectionState}`);
      if (!this.closed) this.onState(pc.connectionState);
    };
    this.note("offer");
    const offer = await pc.createOffer();
    await pc.setLocalDescription(offer);
    if (this.closed) return;
    const unsub = await this.hass.connection.subscribeMessage((msg) => this.signal(msg), {
      type: "camera/webrtc/offer",
      entity_id: this.entity,
      offer: offer.sdp,
    });
    if (this.closed) unsub();
    else this.unsub = unsub;
  }

  async signal(msg) {
    if (this.closed || !this.pc) return;
    try {
      switch (msg.type) {
        case "session":
          this.note("session");
          this.session = msg.session_id;
          for (const c of this.pending.splice(0)) this.sendCandidate(c);
          break;
        case "answer":
          this.note("answer");
          await this.pc.setRemoteDescription({ type: "answer", sdp: msg.answer });
          break;
        case "candidate":
          await this.pc.addIceCandidate(msg.candidate);
          break;
        case "error":
          this.onError(`${msg.code}: ${msg.message}`);
          break;
      }
    } catch (err) {
      this.onError(err.message || String(err));
    }
  }

  sendCandidate(candidate) {
    this.hass
      .callWS({
        type: "camera/webrtc/candidate",
        entity_id: this.entity,
        session_id: this.session,
        candidate,
      })
      .catch(() => {});
  }

  close() {
    this.closed = true;
    if (this.unsub) {
      try {
        this.unsub(); // HA closes the WebRTC session
      } catch {
        /* already closed */
      }
      this.unsub = null;
    }
    if (this.pc) this.pc.close();
    this.pc = null;
  }
}

const STYLE = `
  :host { display: block; }
  ha-card { overflow: hidden; }
  .view { position: relative; background: #000; aspect-ratio: 16 / 9; }
  video { width: 100%; height: 100%; object-fit: contain; display: block; }
  .status { position: absolute; inset: 0; display: flex; align-items: center;
            justify-content: center; color: #fff; text-align: center; padding: 16px;
            pointer-events: none; text-shadow: 0 1px 3px #000; }
  .notice { position: absolute; left: 0; right: 0; top: 0; padding: 6px 12px;
            background: rgba(0, 0, 0, .6); color: #fff; font-size: 13px; white-space: pre-wrap; }
  .debug { margin: 0; padding: 8px 12px; font: 11px/1.4 monospace; white-space: pre-wrap;
           word-break: break-all; color: var(--secondary-text-color);
           border-top: 1px solid var(--divider-color, #e0e0e0); }
  .sound { position: absolute; left: 12px; bottom: 12px; border: 0; border-radius: 20px;
           padding: 8px 14px; font: inherit; cursor: pointer; color: #fff;
           background: rgba(0, 0, 0, .55); }
  /* Buttons under the video, drawn like Home Assistant's tile cards. */
  .actions { display: flex; gap: 8px; padding: 8px; }
  .opens { display: contents; }
  .tile { flex: 1 1 0; min-width: 0; display: flex; align-items: center; gap: 10px;
          min-height: 56px; padding: 10px; box-sizing: border-box; cursor: pointer;
          font: inherit; font-size: 14px; font-weight: 500; line-height: 20px; text-align: left;
          color: var(--primary-text-color);
          background: var(--ha-card-background, var(--card-background-color, #fff));
          border: var(--ha-card-border-width, 1px) solid var(--ha-card-border-color, var(--divider-color, #e0e0e0));
          border-radius: var(--ha-card-border-radius, 12px);
          --tile-color: var(--state-icon-color, #44739e); }
  .tile:hover:not(:disabled) { background: color-mix(in srgb, var(--primary-text-color) 4%,
          var(--ha-card-background, var(--card-background-color, #fff))); }
  .tile .icon { flex: none; width: 36px; height: 36px; border-radius: 18px; display: flex;
                align-items: center; justify-content: center; color: var(--tile-color); }
  .tile ha-icon { --mdc-icon-size: 24px; }
  .tile span { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .tile.on, .tile.confirm { border-color: var(--tile-color); }
  .tile.on .icon, .tile.confirm .icon { background: color-mix(in srgb, var(--tile-color) 20%, transparent); }
  .tile.on { --tile-color: var(--error-color, #db4437); }
  .tile.confirm { --tile-color: var(--warning-color, #ffa600); }
  .tile:disabled { opacity: .45; cursor: default; }
  .still { position: absolute; inset: 0; width: 100%; height: 100%; object-fit: contain; }
  .live { position: absolute; left: 50%; top: 50%; transform: translate(-50%, -50%);
          display: flex; align-items: center; gap: 6px; border: 0; border-radius: 24px;
          padding: 10px 20px 10px 14px; font: inherit; font-size: 15px; font-weight: 500;
          cursor: pointer; color: #fff; background: rgba(0, 0, 0, .55); }
  .live ha-icon { --mdc-icon-size: 26px; }
  .caption { position: absolute; right: 10px; bottom: 8px; padding: 2px 8px; border-radius: 10px;
             font-size: 12px; color: #fff; background: rgba(0, 0, 0, .5); }
  [hidden] { display: none !important; }
`;

class AnjieloTalkCard extends HTMLElement {
  constructor() {
    super();
    this._rtc = null;
    this._state = "idle"; // idle | connecting | connected
    this._talking = false;
    this._mic = null; // the microphone MediaStream while talking
    this._openEntities = {}; // gate / lock -> button entity, found on talk_entity's device
    this._confirming = null; // the open button waiting for its second tap
    this._paused = true; // showing the photo, not the live video
    this._decided = false; // the first live-or-photo choice is made
    this._viewer = viewerId(); // this card's viewer lease on the bridge
    this._lastFrame = 0; // when a picture was last painted
    this._leaseOn = false;
    this._onVisibility = () => {
      if (document.visibilityState === "hidden") {
        this._hiddenLive = !this._paused ? Date.now() : 0;
        this._stop();
        this._paused = true;
        this._update();
      } else if (this.isConnected) {
        // Back soon after leaving it live: live again. Otherwise the photo.
        if (this._hiddenLive && Date.now() - this._hiddenLive < (this._idleMs || Infinity)) {
          this._paused = false;
        }
        this._hiddenLive = 0;
        this._checkRing();
        this._autoOpen();
        this._update();
      }
    };
  }

  static getStubConfig(hass) {
    const talk = Object.values(hass.entities || {}).find(
      (e) => e.platform === "anjielo" && e.translation_key === "talk",
    );
    if (talk) return { talk_entity: talk.entity_id };
    const cams = Object.keys(hass.states).filter((e) => e.startsWith("camera."));
    return { talk_entity: cams.find((e) => e.endsWith("_talk")) || cams[0] || "" };
  }

  /* The card editor (HA's own form): camera and open buttons. */
  static getConfigForm() {
    const T = texts(document.documentElement.lang); // HA sets it to the user's language
    return {
      schema: [
        {
          name: "talk_entity",
          required: true,
          selector: { entity: { domain: "camera", integration: "anjielo" } },
        },
        {
          name: "open_buttons",
          selector: {
            select: {
              multiple: true,
              mode: "list",
              options: OPEN_BUTTONS.map((b) => ({
                value: b.key,
                label: T[b.translation_key],
              })),
            },
          },
        },
      ],
      computeLabel: (s) =>
        ({ talk_entity: T.editor_talk_entity, open_buttons: T.editor_open_buttons })[s.name],
      computeHelper: (s) => (s.name === "open_buttons" ? T.editor_open_buttons_help : undefined),
    };
  }

  setConfig(config) {
    const cam = (v) => typeof v === "string" && v.startsWith("camera.");
    if (!config || !(cam(config.talk_entity) || cam(config.entity))) {
      throw new Error(texts(document.documentElement.lang).error_talk_entity);
    }
    this._config = config;
    this._canTalk = cam(config.talk_entity);
    this._sdEntity = cam(config.sd_entity) ? config.sd_entity : null;
    this._hasSd = this._canTalk && !!this._sdEntity;
    this._qualityEntity =
      typeof config.quality_entity === "string" && config.quality_entity.startsWith("select.")
        ? config.quality_entity
        : null;
    this._startLive = config.start === "live";
    const idle = Number(config.idle_timeout);
    this._idleMs = (Number.isFinite(idle) && idle >= 0 ? idle : IDLE_TIMEOUT_S) * 1000;
    this._siblingsDone = false;
    this._userLabels = config.labels || {};
    // null: follow the device page (buttons not hidden there)
    this._openButtons =
      Array.isArray(config.open_buttons) && config.open_buttons.length
        ? OPEN_BUTTONS.filter((b) => config.open_buttons.includes(b.key))
        : null;
    this._openEntities = {};
    this._confirming = null;
    this._render();
  }

  /* The texts: in Home Assistant's language, then those given in the card's labels. */
  get _labels() {
    return { ...texts(language(this._hass)), ...(this._userLabels || {}) };
  }

  set hass(hass) {
    this._hass = hass;
    this._findSiblings();
    this._decide();
    this._checkRing();
    if (this._rtc && this._offline()) {
      this._stopMic(); // the intercom (or the bridge) is gone: no call either
      this._waitOnline();
    } else if (this.isConnected && !this._rtc) this._autoOpen();
    else if (this._rtc && this._qualityEntity && this._sd() !== this._openedSd) {
      this._open(); // the video quality setting changed (here or on another screen)
    }
    this._update();
  }

  getCardSize() {
    return 5;
  }

  connectedCallback() {
    document.addEventListener("visibilitychange", this._onVisibility);
    this._decide();
    if (this._hass && this._config && !this._rtc) this._autoOpen();
  }

  disconnectedCallback() {
    document.removeEventListener("visibilitychange", this._onVisibility);
    this._stop(); // leaving the page ends the view and any call
  }

  _render() {
    if (!this.shadowRoot) {
      this.attachShadow({ mode: "open" });
      this.shadowRoot.innerHTML = `
        <style>${STYLE}</style>
        <ha-card>
          <div class="view" id="view">
            <video playsinline autoplay muted></video>
            <img class="still" id="still" alt="" hidden>
            <audio autoplay></audio>
            <button class="live" id="live" hidden><ha-icon icon="mdi:play"></ha-icon><span></span></button>
            <div class="caption" id="caption" hidden></div>
            <div class="status" id="status"></div>
            <div class="notice" id="notice" hidden></div>
            <button class="sound" id="sound" hidden></button>
          </div>
          <div class="actions" id="actions" hidden>
            <button class="tile talk" id="talk"><div class="icon"><ha-icon></ha-icon></div><span></span></button>
            <div class="opens" id="opens"></div>
          </div>
          <pre class="debug" id="debug" hidden></pre>
        </ha-card>`;
      this._video = this.shadowRoot.querySelector("video");
      this._audio = this.shadowRoot.querySelector("audio");
      this._$("talk").addEventListener("click", () => this._toggleTalk());
      // Any touch on the card counts as watching; a tap on the photo goes live.
      this.shadowRoot.querySelector("ha-card").addEventListener("pointerdown", () => this._touch());
      this._$("view").addEventListener("click", (ev) => {
        if (!this._paused || ev.target.closest(".sound")) return;
        this._paused = false;
        this._failedAt = 0;
        this._open();
      });
      this._video.addEventListener("playing", () => this._watchFrames());
      this._$("sound").addEventListener("click", () => {
        this._audio.play().catch(() => {});
        this._$("sound").hidden = true;
      });
    }
    this._update();
  }

  _$(id) {
    return this.shadowRoot.getElementById(id);
  }

  _update(error) {
    if (!this.shadowRoot) return;
    const L = this._labels;
    const talk = this._$("talk");
    talk.hidden = !this._canTalk;
    talk.querySelector("span").textContent = this._talking ? L.stop : L.talk;
    talk.querySelector("ha-icon").icon = this._talking ? "mdi:phone-hangup" : "mdi:microphone";
    talk.classList.toggle("on", this._talking);
    this._$("sound").textContent = L.sound_on;
    this._updateActions();
    if (error !== undefined) this._error = error;
    const status = this._$("status");
    this._updateStill();
    const offline = this._hass && this._config ? this._offline() : null;
    status.textContent = offline
      ? this._offlineText(offline)
      : this._error || (!this._paused && this._state === "connecting" ? L.connecting : "");
    status.hidden = !status.textContent;
    // No "Live" over an error: it could not start, and it hides the text.
    if (status.textContent) this._$("live").hidden = true;
  }

  /* Photo mode: the newest event photo of the device, its time, and "Live". */
  _updateStill() {
    const still = this._$("still");
    const live = this._$("live");
    const caption = this._$("caption");
    live.querySelector("span").textContent = this._labels.live;
    live.hidden = !this._paused;
    let best = null;
    for (const e of this._photoEntities || []) {
      const st = this._hass && this._hass.states[e.entity_id];
      if (!st || !st.attributes.entity_picture || isNaN(Date.parse(st.state))) continue;
      if (!best || Date.parse(st.state) > Date.parse(best.st.state)) best = { e, st };
    }
    // The photo stays until the live video paints its first picture.
    still.hidden = !best || (!this._paused && this._painted);
    caption.hidden = !best || !this._paused;
    if (!best) return;
    if (still.dataset.src !== best.st.attributes.entity_picture) {
      still.dataset.src = best.st.attributes.entity_picture;
      still.src = best.st.attributes.entity_picture;
    }
    caption.textContent = this._photoTime(new Date(best.st.state));
  }

  /* When the photo was taken: its time, with its date if not today, in the
     time format, date format and time zone of the user's Home Assistant
     profile (the time like the Activity card). */
  _photoTime(at) {
    const time = formatTime(this._hass, at);
    if (dayNumber(this._hass, at) === dayNumber(this._hass, new Date())) return time;
    return `${formatShortDate(this._hass, at)}, ${time}`;
  }

  /* The row under the video: Talk, then one open button per chosen entity found on the device. */
  _updateActions() {
    const row = this._$("opens");
    const ents = (this._hass && this._hass.entities) || {};
    const shown = (
      this._openButtons ||
      OPEN_BUTTONS.filter((b) => {
        const e = ents[this._openEntities[b.key]];
        return e && !e.hidden;
      })
    ).filter((b) => this._openEntities[b.key]);
    const keys = shown.map((b) => b.key).join(",");
    if (row.dataset.keys !== keys) {
      row.dataset.keys = keys;
      row.replaceChildren(
        ...shown.map((b) => {
          const btn = document.createElement("button");
          btn.className = "tile open";
          btn.dataset.key = b.key;
          const icon = document.createElement("div");
          icon.className = "icon";
          icon.append(document.createElement("ha-icon"));
          btn.append(icon, document.createElement("span"));
          btn.addEventListener("click", () => this._openPress(b.key));
          return btn;
        }),
      );
    }
    this._$("actions").hidden = !shown.length && !this._canTalk;
    for (const btn of row.children) {
      const b = OPEN_BUTTONS.find((x) => x.key === btn.dataset.key);
      const entity = this._openEntities[b.key];
      const st = this._hass && this._hass.states[entity];
      const confirm = this._confirming === b.key;
      btn.classList.toggle("confirm", confirm);
      btn.disabled = !st || st.state === "unavailable";
      btn.querySelector("ha-icon").icon = b.icon;
      const L = this._labels;
      btn.querySelector("span").textContent = confirm ? L.confirm : L[b.translation_key];
    }
  }

  /* First tap arms the button, a second one within a few seconds opens. */
  _openPress(key) {
    clearTimeout(this._confirmTimer);
    if (this._confirming !== key) {
      this._confirming = key;
      this._confirmTimer = setTimeout(() => {
        this._confirming = null;
        this._update();
      }, CONFIRM_MS);
      this._update();
      return;
    }
    this._confirming = null;
    this._update();
    this._hass
      .callService("button", "press", { entity_id: this._openEntities[key] })
      .catch((err) => {
        this._notice(err.message || String(err));
      });
  }

  _notice(text) {
    const n = this._$("notice");
    n.textContent = text || "";
    n.hidden = !text;
  }

  _debugNote() {
    if (!this._config || !this._config.debug || !this._rtc) return;
    this._debugText(
      [this._rtc.history.join(" "), this._audioStats || ""].filter(Boolean).join("\n"),
    );
  }

  /* Debug mode: the technical detail under the buttons, off the picture. */
  _debugText(text) {
    const n = this._$("debug");
    n.textContent = text || "";
    n.hidden = !text;
  }

  /* Debug: received audio every 2 s (losses, concealed holes, jitter), to
     tell network cuts from silence sent by the intercom. */
  async _pollAudioStats() {
    const pc = this._rtc && this._rtc.pc;
    if (!pc) return;
    const st = await pc.getStats();
    let a = null;
    let proto = "?";
    st.forEach((r) => {
      if (r.type === "inbound-rtp" && r.kind === "audio") a = r;
      if (r.type === "candidate-pair" && r.nominated && r.state === "succeeded") {
        const l = st.get(r.localCandidateId);
        if (l) proto = l.protocol;
      }
    });
    if (!a) return;
    const prev = this._audioPrev || a;
    const dt = Math.max((a.timestamp - prev.timestamp) / 1000, 0.001);
    const recv = (a.totalSamplesReceived || 0) - (prev.totalSamplesReceived || 0);
    const conc = (a.concealedSamples || 0) - (prev.concealedSamples || 0);
    const silent = (a.silentConcealedSamples || 0) - (prev.silentConcealedSamples || 0);
    this._audioPrev = a;
    this._audioStats =
      `${this._openedSd ? "sd" : "hd"} audio (${proto}): ${a.packetsReceived} pkts, lost ${a.packetsLost}, ` +
      `jitter ${Math.round((a.jitter || 0) * 1000)} ms, ` +
      `concealed ${recv ? Math.round((100 * conc) / recv) : 0}% (silent ${recv ? Math.round((100 * silent) / recv) : 0}%), ` +
      `level ${(a.audioLevel || 0).toFixed(2)}, ${dt.toFixed(0)} s`;
    this._debugNote();
  }

  /* SD video? As set in the integration's video quality setting. */
  _sd() {
    if (!this._hasSd || !this._qualityEntity) return false;
    const st = this._hass && this._hass.states[this._qualityEntity];
    return !!st && st.state === "sd";
  }

  /* sd_entity / quality_entity not given: take them from talk_entity's device
     (the integration's "talk_sd" camera and "video_quality" setting). A
     disabled SD camera is not listed: HD only. */
  _findSiblings() {
    if (this._siblingsDone || !this._canTalk || !this._hass || !this._hass.entities) return;
    this._siblingsDone = true;
    const ents = this._hass.entities;
    const talk = ents[this._config.talk_entity];
    if (!talk || !talk.device_id) return;
    const sibling = (domain, key) =>
      Object.values(ents).find(
        (e) =>
          e.device_id === talk.device_id &&
          e.platform === talk.platform &&
          e.translation_key === key &&
          e.entity_id.startsWith(domain + "."),
      );
    if (!this._sdEntity) {
      const sd = sibling("camera", "talk_sd");
      if (sd) {
        this._sdEntity = sd.entity_id;
        this._hasSd = true;
      }
    }
    if (!this._qualityEntity) {
      const q = sibling("select", "video_quality");
      if (q) this._qualityEntity = q.entity_id;
    }
    for (const b of OPEN_BUTTONS) {
      const e = sibling("button", b.translation_key);
      if (e) this._openEntities[b.key] = e.entity_id;
    }
    this._photoEntities = Object.values(ents).filter(
      (e) =>
        e.device_id === talk.device_id &&
        e.platform === talk.platform &&
        e.entity_id.startsWith("image."),
    );
    const conn = sibling("binary_sensor", "connection");
    this._connEntity = conn ? conn.entity_id : null;
    const ring = sibling("event", "doorbell");
    this._ringEntity = ring ? ring.entity_id : null;
  }

  _ringTime() {
    const st = this._ringEntity && this._hass && this._hass.states[this._ringEntity];
    const t = st ? Date.parse(st.state) : NaN;
    return isNaN(t) ? 0 : t;
  }

  /* Live or photo when the card opens: live if asked (start: live, "?live=1" in
   * the address: the doorbell notification) or if the doorbell just rang. */
  _decide() {
    if (this._decided || !this._hass || !this._config || !this.isConnected) return;
    this._decided = true;
    this._seenRing = this._ringTime();
    let asked = false;
    try {
      const url = new URL(location.href);
      if (url.searchParams.has("live")) {
        asked = true;
        url.searchParams.delete("live"); // a later visit opens on the photo again
        history.replaceState(history.state, "", url.pathname + url.search + url.hash);
      }
    } catch {
      /* address not readable: no deep link to the live view */
    }
    if (
      this._startLive ||
      asked ||
      (this._seenRing && Date.now() - this._seenRing < RECENT_RING_MS)
    ) {
      this._paused = false;
    }
  }

  /* The doorbell rang while the card is on screen: live. */
  _checkRing() {
    if (!this._decided) return;
    const t = this._ringTime();
    if (t > (this._seenRing || 0)) {
      this._seenRing = t;
      if (
        document.visibilityState === "visible" &&
        this.isConnected &&
        Date.now() - t < RECENT_RING_MS
      ) {
        this._paused = false;
      }
    }
  }

  /* Viewer lease on the bridge; seconds 0 ends it. An integration or bridge
   * without leases answers with an error or {lease: false}: ignored. */
  _lease(entity, seconds) {
    if (!this._hass) return Promise.resolve();
    return this._hass
      .callWS({ type: "anjielo/viewer", entity_id: entity, viewer_id: this._viewer, seconds })
      .then(() => {
        this._leaseOn = seconds > 0;
      })
      .catch(() => {});
  }

  /* Talk released: the bridge ends the call at once (and frees the indoor
   * monitor) instead of after 2 s without microphone packets. An older
   * integration or bridge answers with an error or {ended: false}: the call
   * then ends on its own after the silence. */
  _endCall() {
    if (!this._hass || !this._leaseEntity) return;
    this._hass.callWS({ type: "anjielo/talk_end", entity_id: this._leaseEntity }).catch(() => {});
  }

  /* Pictures painted on screen (requestVideoFrameCallback: nothing is painted
   * on a hidden page or a locked phone). Older browsers: the clock moving. */
  _watchFrames() {
    const v = this._video;
    if (this._frameWatch === v.srcObject) return;
    this._frameWatch = v.srcObject;
    if (v.requestVideoFrameCallback) {
      const tick = () => {
        this._lastFrame = Date.now();
        if (!this._painted) {
          this._painted = true;
          this._update();
        }
        if (this._rtc && v.srcObject === this._frameWatch) v.requestVideoFrameCallback(tick);
      };
      v.requestVideoFrameCallback(tick);
    } else {
      let last = -1;
      clearInterval(this._frameTimer);
      this._frameTimer = setInterval(() => {
        if (!this._rtc) return clearInterval(this._frameTimer);
        if (document.visibilityState === "visible" && v.currentTime !== last) {
          this._lastFrame = Date.now();
          if (!this._painted) {
            this._painted = true;
            this._update();
          }
        }
        last = v.currentTime;
      }, 1000);
    }
  }

  /* Every LEASE_RENEW_MS while live: renew the lease if pictures are painted
   * (or the session is still connecting); none for NO_PICTURE_MS: photo. */
  _leaseTick(entity) {
    if (!this._rtc) return;
    const now = Date.now();
    const visible = document.visibilityState === "visible";
    if (
      visible &&
      (this._state === "connecting" || now - this._lastFrame < PAINTED_MS || this._talking)
    ) {
      this._lease(entity, LEASE_S);
    }
    if (
      this._state === "connected" &&
      !this._talking &&
      now - Math.max(this._lastFrame, this._liveSince) > NO_PICTURE_MS
    ) {
      this._paused = true;
      this._close();
      this._update(this._labels.no_picture); // cleared by the next open
    }
  }

  /* Open the session when nothing runs; after a failure, wait before trying again. */
  _autoOpen() {
    if (this._paused) return;
    if (this._failedAt && Date.now() - this._failedAt < 15000) return;
    this._open();
  }

  _open() {
    if (!this._hass || !this._config || document.visibilityState === "hidden") return;
    if (this._offline()) return this._waitOnline();
    if (this._waitStart) {
      // Back online: live only if asked recently (within idle_timeout).
      const waited = Date.now() - this._waitStart;
      this._waitStart = 0;
      if (this._idleMs && waited > this._idleMs) {
        this._paused = true;
        this._update();
        return;
      }
    }
    this._close();
    this._paused = false;
    this._state = "connecting";
    this._update("");
    const sd = this._sd();
    this._openedSd = sd;
    const entity = !this._canTalk
      ? this._config.entity
      : sd
        ? this._sdEntity
        : this._config.talk_entity;
    // The lease first: the bridge refuses the stream without one.
    const seq = (this._openSeq = (this._openSeq || 0) + 1);
    this._lease(entity, LEASE_S).then(() => {
      if (seq === this._openSeq && this._state === "connecting" && !this._rtc)
        this._connect(entity);
    });
  }

  /* Why the stream cannot be had now: "bridge" (the bridge is unreachable),
   * "intercom" (the bridge cannot reach the intercom), or null. From the
   * integration's Connection sensor; an older integration without it: from
   * the camera going unavailable. */
  _offline() {
    const states = (this._hass && this._hass.states) || {};
    if (this._connEntity) {
      const st = states[this._connEntity];
      if (!st || st.state === "unavailable") return "bridge";
      return st.state === "off" ? "intercom" : null;
    }
    const cam = states[this._canTalk ? this._config.talk_entity : this._config.entity];
    return cam && cam.state === "unavailable" ? "intercom" : null;
  }

  /* The offline text: "Intercom offline since 06:58", or the bridge. */
  _offlineText(why) {
    const L = this._labels;
    if (why === "bridge") return L.bridge_unreachable;
    const st = this._connEntity && this._hass.states[this._connEntity];
    const since = st && Date.parse(st.attributes.since);
    return since ? L.offline_since.replace("{time}", this._photoTime(new Date(since))) : L.offline;
  }

  /* Asked to go live while offline: no stream (it would only be refused),
   * the photo with the offline text, and the bridge asked to try the intercom
   * now (a short viewer lease does it). Live by itself once back. */
  _waitOnline() {
    if (this._rtc) this._close();
    this._state = "idle";
    this._painted = false; // the photo, not the last (frozen) picture
    if (this._video) this._video.srcObject = null;
    if (!this._waitStart) this._waitStart = Date.now();
    const why = this._offline();
    if (why === "intercom" && Date.now() - (this._wokeAt || 0) > WAKE_MS) {
      this._wokeAt = Date.now();
      const entity = !this._canTalk
        ? this._config.entity
        : this._sd()
          ? this._sdEntity
          : this._config.talk_entity;
      this._hass
        .callWS({ type: "anjielo/viewer", entity_id: entity, viewer_id: this._viewer, seconds: 10 })
        .catch(() => {});
    }
    this._update();
  }

  _connect(entity) {
    let picture = null; // set on the <video> with its first track: the last picture stays meanwhile
    const rtc = new HaWebRTC(this._hass, entity, {
      talk: this._canTalk,
      onTrack: (track) => {
        if (rtc !== this._rtc) return;
        if (track.kind === "audio") {
          this._audio.srcObject = new MediaStream([track]);
          this._audio.play().catch(() => {}); // allowed once the user tapped Talk
          return;
        }
        if (!picture) {
          picture = new MediaStream();
          this._video.srcObject = picture;
          this._video.addEventListener("playing", () => rtc.note("playing"), { once: true });
        }
        picture.addTrack(track);
        this._video.play().catch(() => {});
      },
      onState: (state) => {
        if (rtc !== this._rtc) return;
        if (state === "connected") {
          this._failedAt = 0;
          this._state = "connected";
          this._update();
        } else if (state === "failed") {
          rtc.diagnose().then((d) => {
            if (rtc === this._rtc) this._fail(d);
          });
        }
      },
      onError: (msg) => {
        if (rtc === this._rtc) this._fail(msg);
      },
      onNote: () => this._debugNote(),
    });
    if (this._mic) rtc.setMic(this._mic.getAudioTracks()[0]);
    this._rtc = rtc;
    clearInterval(this._statsTimer);
    this._audioPrev = null;
    this._audioStats = "";
    if (this._config.debug) {
      this._statsTimer = setInterval(() => this._pollAudioStats().catch(() => {}), 2000);
    }
    rtc.open().catch((err) => {
      if (rtc === this._rtc) this._fail(err.message || String(err));
    });
    this._liveSince = Date.now();
    this._painted = false;
    this._leaseEntity = entity;
    clearInterval(this._leaseTimer);
    this._leaseTimer = setInterval(() => this._leaseTick(entity), LEASE_RENEW_MS);
    this._touch();
  }

  /* (Re)starts the idle countdown; it never runs out during a call. */
  _touch() {
    clearTimeout(this._idleTimer);
    if (!this._idleMs || !this._rtc) return;
    this._idleTimer = setTimeout(() => {
      if (!this._rtc) return;
      if (this._talking) return this._touch();
      this._paused = true;
      this._close(); // back to the photo
      this._update();
    }, this._idleMs);
  }

  _close() {
    clearInterval(this._statsTimer);
    clearTimeout(this._idleTimer);
    clearInterval(this._leaseTimer);
    clearInterval(this._frameTimer);
    this._openSeq = (this._openSeq || 0) + 1; // a pending open is dropped
    this._waitStart = 0; // no longer waiting for the intercom to come back
    this._frameWatch = null;
    if (this._leaseOn && this._leaseEntity) this._lease(this._leaseEntity, 0); // view closed
    this._leaseOn = false;
    if (this._rtc) this._rtc.close();
    this._rtc = null;
    this._state = "idle";
  }

  /* A short text on the video; the technical detail in the console, and
   * under the buttons with debug. */
  _fail(detail) {
    console.warn(`anjielo-talk-card: ${detail}`);
    if (this._config && this._config.debug) this._debugText(detail);
    const error = this._labels.connection_failed;
    this._failedAt = Date.now();
    this._close();
    this._stopMic();
    this._update(error);
  }

  async _toggleTalk() {
    if (this._talking) {
      this._stopMic();
      this._endCall();
      // The gate's sound only comes during a call: cut what is still on its
      // way (go2rtc, network, the phone's jitter buffer) at once.
      this._audio.muted = true;
      this._update();
      return;
    }
    this._audio.muted = false;
    // Inside the tap: a phone lets a page play sound only from a user gesture.
    this._audio.play().catch(() => {
      if (this._audio.srcObject) this._$("sound").hidden = false;
    });
    this._talking = true;
    this._paused = false; // Talk on a paused view resumes it
    this._notice("");
    this._update();
    if (!window.isSecureContext || !navigator.mediaDevices) {
      // Plain http (such as the companion app on its local address): browsers
      // offer no microphone at all there.
      this._talking = false;
      this._notice(this._labels.needs_https);
      this._update();
      return;
    }
    let mic;
    try {
      mic = await navigator.mediaDevices.getUserMedia({
        audio: { echoCancellation: true, noiseSuppression: true, autoGainControl: true },
      });
    } catch (err) {
      // Refused, or page not on HTTPS: no voice, so no call either.
      this._talking = false;
      this._notice(`${this._labels.no_microphone} (${err.name || err})`);
      this._update();
      return;
    }
    if (!this._talking) {
      for (const t of mic.getTracks()) t.stop(); // stopped while asking
      return;
    }
    this._mic = mic;
    if (this._rtc) this._rtc.setMic(mic.getAudioTracks()[0]);
    else this._autoOpen();
  }

  _stopMic() {
    if (this._rtc && this._mic) this._rtc.setMic(null); // the bridge ends the call after a short silence
    if (this._mic) for (const t of this._mic.getTracks()) t.stop();
    this._mic = null;
    this._talking = false;
  }

  _stop() {
    this._stopMic();
    this._close();
    if (this._video) this._video.srcObject = null;
    if (this._audio) this._audio.srcObject = null;
    this._update();
  }
}

if (!customElements.get("anjielo-talk-card")) {
  customElements.define("anjielo-talk-card", AnjieloTalkCard);
  window.customCards = window.customCards || [];
  window.customCards.push({
    type: "anjielo-talk-card",
    name: texts(document.documentElement.lang).card_name,
    description: texts(document.documentElement.lang).card_description,
  });
  console.info(`anjielo-talk-card ${VERSION}`);
}
