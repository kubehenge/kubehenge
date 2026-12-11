### Fixed

- **Lost hosts:** a guest agent that does not answer no longer stops the hold on a lost host's machines or the storage conditions in the same round.
- **etcd disk:** the slow-disk warning stays while any etcd member could not be read, instead of clearing on the members that answered.
