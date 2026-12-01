### Fixed

- **Scale:** it refuses a count the node addresses cannot hold, and with nothing valid to send it says why its button is off.
- **Dialogs:** they scroll to and focus the first error on submit, and the blocked-reason tooltip stays inside the window.
- **Palette:** it puts the open cluster first, offers Edit entries for its options, and no longer picks another cluster's entry first.
- **Palette actions:** it adds a pool, backs up, takes an etcd snapshot, restores and reviews the plan.
- **etcd snapshots and VM ID range:** they show as fixed at creation, and the server refuses a change to either.
- **Delete cluster:** it accepts the name with stray spaces. Download spec confirms with a toast, and a Summary machine tile opens Machines with it marked.
- **Edit limit and Restore namespaces:** they show their errors inline and keep the button off until the values are valid.
- **Machine sizes:** they have an upper bound in the class and in the forms.
- **Hosted add-ons:** an invalid host name or mail setting shows a field error instead of being staged.
- **Backup key:** the form has one submit, which says why it is off.
- **Health:** every fault opens with Details.
- **Top bar:** it fits at 768 pixels wide.
