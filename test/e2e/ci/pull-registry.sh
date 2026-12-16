# shellcheck shell=sh
# Sourced by up.sh and build.sh. Pulls REGISTRY_IMAGE and, when Docker Hub keeps refusing, leaves
# it naming Google's mirror of Docker Hub, by the same digest.
pull_registry_image() {
    # Docker Hub's token service answers 5xx for hours at times, so a failed pull is tried again a
    # minute later, then from the mirror.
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
