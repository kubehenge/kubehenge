### Fixed

- A cluster whose certificate domain or host names have accented or non-Latin characters can be changed and upgraded again. Every change was refused until the name was replaced.
- A cluster whose GitOps repository or sign-in Secret has a name Kubehenge now keeps can be changed and upgraded again.
- A delete-etcd-snapshots annotation set to anything but "true" no longer blocks later changes to the cluster. The snapshots are kept.
