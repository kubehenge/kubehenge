### Fixed

- **Scale:** it refuses a count the node addresses cannot hold, and with nothing valid to send it says why its button is off.
- **Dialogs:** they scroll to and focus the first error on submit, and the blocked-reason tooltip stays inside the window.
- **Palette:** it puts the open cluster first, offers Edit entries for its options, and no longer picks another cluster's entry first.
- **etcd snapshots:** they show as fixed at creation, since the API cannot change them afterwards.
- **Delete cluster:** it accepts the name with stray spaces. Download spec confirms with a toast, and a Summary machine tile opens Machines with it marked.
- **Edit limit and Restore namespaces:** they show their errors inline and keep the button off until the values are valid.
