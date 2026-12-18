#!/usr/bin/env bash
# shellcheck disable=SC2154

set -euo pipefail

# User-defined variables
PUSHOVER_ENABLED="${PUSHOVER_ENABLED:-false}"
PUSHOVER_USER_KEY="${PUSHOVER_USER_KEY:-required}"
PUSHOVER_TOKEN="${PUSHOVER_TOKEN:-required}"
XXX_CATEGORY="${XXX_CATEGORY:-xxx}"
XXX_INBOX="${XXX_INBOX:-/media/xxx/import}"

# Function to set release variables from SABnzbd
set_sab_vars() {
    RELEASE_NAME="${SAB_FILENAME:-}"
    RELEASE_DIR="${SAB_COMPLETE_DIR:-}"
    RELEASE_CAT="${SAB_CAT:-}"
    RELEASE_SIZE="${SAB_BYTES:-}"
    RELEASE_STATUS="${SAB_PP_STATUS:-}"
    RELEASE_INDEXER="${SAB_URL:-}"
    RELEASE_TYPE="NZB"
}

# Function to set release variables from qBittorrent
set_qb_vars() {
    RELEASE_NAME="$1"      # %N
    RELEASE_DIR="$2"       # %F
    RELEASE_CAT="$3"       # %L
    RELEASE_SIZE="$4"      # %Z
    RELEASE_INDEXER="$5"   # %T
    RELEASE_STATUS=0       # Always 0 for qBittorrent
    RELEASE_TYPE="Torrent"
}

# Function to send pushover notification
send_pushover_notification() {
    local pushover_message status_code json_data indexer_host
    indexer_host=$(printf '%s' "${RELEASE_INDEXER}" | awk -F/ '{print $3}')
    printf -v pushover_message \
        "<b>%s</b><small>\n<b>Category:</b> %s</small><small>\n<b>Indexer:</b> %s</small><small>\n<b>Size:</b> %s</small>" \
            "${RELEASE_NAME%.*}" \
            "${RELEASE_CAT}" \
            "${indexer_host}" \
            "$(numfmt --to iec --format "%8.2f" "${RELEASE_SIZE}")"

    json_data=$(jq -n \
        --arg token "${PUSHOVER_TOKEN}" \
        --arg user "${PUSHOVER_USER_KEY}" \
        --arg title "${RELEASE_TYPE} Downloaded" \
        --arg message "${pushover_message}" \
        '{token: $token, user: $user, title: $title, message: $message, priority: -2, html: 1}')

    status_code=$(curl \
        --silent \
        --write-out "%{http_code}" \
        --output /dev/null \
        --request POST \
        --header "Content-Type: application/json" \
        --data-binary "${json_data}" \
        "https://api.pushover.net/1/messages.json"
    )

    printf "pushover notification returned with HTTP status code %s and payload: %s\n" \
        "${status_code}" \
        "$(printf '%s' "${json_data}" | jq --compact-output)" >&2
}

# Hard link a finished xxx torrent into the inbox for manual sorting, so the
# torrent keeps seeding from its own copy. Needs one mount covering both trees.
link_to_xxx_inbox() {
    local target
    target="${XXX_INBOX}/$(basename "${RELEASE_DIR}")"
    if [[ -e "${target}" ]]; then
        printf "skipping hard link, %s already exists\n" "${target}" >&2
        return 0
    fi
    mkdir -p "${XXX_INBOX}" || return 1
    cp -al "${RELEASE_DIR}" "${target}" || return 1
    printf "hard linked %s into %s\n" "${RELEASE_DIR}" "${target}" >&2
}

main() {
    # Determine the source and set release variables accordingly
    if env | grep -q "^SAB_"; then
        set_sab_vars
    else
        set_qb_vars "$@"
    fi

    # Check if post-processing was successful
    if [[ "${RELEASE_STATUS}" -ne 0 ]]; then
        printf "post-processing failed with sabnzbd status code %s\n" \
            "${RELEASE_STATUS}" >&2
        exit 1
    fi

    # Update permissions on the release directory
    # chmod -R 750 "${RELEASE_DIR}"

    # Hard link xxx downloads into the inbox
    if [[ "${RELEASE_TYPE}" == "Torrent" && ( "${RELEASE_CAT}" == "${XXX_CATEGORY}" || "${RELEASE_CAT}" == "${XXX_CATEGORY}/"* ) ]]; then
        link_to_xxx_inbox || printf "hard link into %s failed\n" "${XXX_INBOX}" >&2
    fi

    # Send pushover notification
    if [[ "${PUSHOVER_ENABLED}" == "true" ]]; then
        send_pushover_notification || printf "pushover notification failed\n" >&2
    fi
}

main "$@"
