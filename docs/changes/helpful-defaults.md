### Before you upgrade

- etcd restores, Headlamp sign-in and Headlamp actions are now on, also where you had switched them off: switch off what you do not want. The upgrade may wait for an administrator to sign in.

### Changed

- etcd restores, the Headlamp sign-in for those who may download the admin kubeconfig, and Headlamp's app catalogue are now on by default.
- Without `VM.GuestAgent.Unrestricted` on `/`, you can still set up and upgrade: etcd restores not yet running stay off until someone who holds it applies.
