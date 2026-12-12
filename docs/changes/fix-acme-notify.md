### Fixed

- **ACME:** after a day of failed orders the interface tries once a day and keeps warning, where it used to stop for good.
- **ACME:** a cancelled DNS-01 order removes its `_acme-challenge` record.
- **ACME:** a new contact email or external account binding registers a new account.
- **ACME:** changing the public address to an IP while ACME is set is refused.
- **Interface certificate:** a warning goes out when the served certificate has under 14 days left, whatever its source. The appliance CA's certificate renews daily while running.
- **Notifications:** a target that did not take a notice gets it again, with a delay that doubles up to an hour. A Resolved notice that no target took is retried too.
- **Notifications:** the Administration page no longer waits on a slow target, and webhook and ntfy redirects count as failures.
- **Notifications:** a failed QUIT after a sent mail no longer repeats it, and one rejected recipient no longer blocks the others.
- **Notifications:** email to a remote server that offers no STARTTLS is refused.
- **Notifications:** a notice no target took in a day is raised again while its problem holds. The Administration page shows a rejected recipient.
