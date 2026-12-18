#!/usr/bin/with-contenv bashio
# shellcheck shell=bash
# Add-on options -> bridge environment, API token, Supervisor discovery.
set -e

TUYA_IP="$(bashio::config 'device_ip')"
TUYA_DEVICE_ID="$(bashio::config 'device_id')"
TUYA_LOCAL_KEY="$(bashio::config 'local_key')"
DEVICE_PASSWORD="$(bashio::config 'device_password')"
AUDIO_GAIN_DB="$(bashio::config 'audio_gain_db')"
TALK_ROTATE="$(bashio::config 'talk_rotate_s')"
LOG_LEVEL="$(bashio::config 'log_level')"
DEVICE_MODEL="$(bashio::config 'device_model' '')"
TUYA_VERSION="$(bashio::config 'protocol_version')"
UNLOCK_DP="$(bashio::config 'unlock_dp' '')"
export TUYA_IP TUYA_DEVICE_ID TUYA_LOCAL_KEY DEVICE_PASSWORD AUDIO_GAIN_DB TALK_ROTATE LOG_LEVEL DEVICE_MODEL TUYA_VERSION UNLOCK_DP
if bashio::config.true 'unlock_media'; then
    export UNLOCK_MEDIA=1
else
    export UNLOCK_MEDIA=0
fi
export DEVICE_NAME="Intercom"
export STREAM_ADDR="" # no raw stream: Home Assistant reads RTSP
# Listen only on the Supervisor's internal network (the host's "hassio"
# interface) unless expose_on_network is on: Home Assistant, its go2rtc, the
# Supervisor's watchdog (and the other add-ons, which need the token like
# everyone) reach it there, the local network does not.
LISTEN_HOST=""
if ! bashio::config.true 'expose_on_network'; then
    LISTEN_HOST="$(ip -4 -o addr show dev hassio 2>/dev/null | awk '{split($4, a, "/"); print a[1]; exit}')"
    if [ -z "${LISTEN_HOST}" ]; then
        bashio::log.warning "No hassio interface: the API and RTSP listen on every interface"
    fi
fi
ANNOUNCE_HOST="${LISTEN_HOST:-127.0.0.1}"
export API_ADDR="${LISTEN_HOST}:8565"
export RTSP_ADDR="${LISTEN_HOST}:8564"
export API_TOKEN_FILE="/data/api_token"
export PHOTO_DIR="/data/photos" # last photos kept across restarts and updates
if bashio::config.true 'peer_from_session'; then
    export MEDIA_PEER_FROM_SESSION=1
else
    export MEDIA_PEER_FROM_SESSION=0
fi
if bashio::config.true 'snapshot_on_event'; then
    export SNAPSHOT_ON_EVENT=1
else
    export SNAPSHOT_ON_EVENT=0
fi

for opt in device_ip device_id local_key; do
    if ! bashio::config.has_value "${opt}"; then
        bashio::exit.nok "Option '${opt}' is required (see the Documentation tab)."
    fi
done
if ! bashio::config.has_value 'device_password'; then
    bashio::log.warning "No device_password: control works, video and photos will not."
fi

# The token protects the API and the RTSP stream. Created once, kept in /data.
if [ ! -s "${API_TOKEN_FILE}" ]; then
    umask 077
    head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n' >"${API_TOKEN_FILE}"
    bashio::log.info "API token generated"
fi

# Start the bridge, then tell Home Assistant where it is once its API answers:
# the integration can then identify the intercom and set itself up (or move an
# existing entry to this add-on) without asking. Home Assistant runs on the
# host network, like this add-on, so it reaches the listen address.
#
# If the bridge stops on its own (crash), it is started again after a pause:
# the Supervisor leaves the add-on stopped in "error" after a crash, and the
# intercom would stay disconnected until someone notices.
stopping=0
bridge=""
trap 'stopping=1; [ -n "${bridge}" ] && kill -TERM "${bridge}" 2>/dev/null' TERM INT

announce() {
    for _ in $(seq 1 30); do
        curl -fs -o /dev/null --max-time 2 "http://${ANNOUNCE_HOST}:8565/api/health" && break
        kill -0 "${bridge}" 2>/dev/null || return 0
        sleep 1
    done
    config=$(bashio::var.json \
        host "${ANNOUNCE_HOST}" \
        port "^8565" \
        rtsp_port "^8564" \
        api_token "$(cat "${API_TOKEN_FILE}")")
    if bashio::discovery "anjielo" "${config}" >/dev/null; then
        bashio::log.info "Anjielo integration announced to Home Assistant"
    else
        bashio::log.warning "Discovery failed: add the Anjielo integration by hand"
    fi
}

while true; do
    /usr/bin/anjielo &
    bridge=$!
    announce
    # On stop, the trap forwards TERM; wait again so the bridge can close the
    # intercom session cleanly before the container ends.
    status=0
    wait "${bridge}" || status=$?
    wait "${bridge}" 2>/dev/null || true
    if [ "${stopping}" = 1 ]; then
        exit "${status}"
    fi
    bashio::log.warning "Bridge stopped unexpectedly (status ${status}): restarting in 5 s"
    sleep 5 &
    wait $! || true
    [ "${stopping}" = 1 ] && exit "${status}"
done
