# shellcheck shell=sh
pull_registry_image() {
    for try in 1 2 3; do
        docker pull -q "${REGISTRY_IMAGE}" > /dev/null && break
        if [ "${try}" -eq 3 ]; then
            REGISTRY_IMAGE=mirror.gcr.io/library/registry@${REGISTRY_IMAGE#*@}
            docker pull -q "${REGISTRY_IMAGE}" > /dev/null
            break
        fi
        sleep 60
    done
}
