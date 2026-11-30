### Changed

- **Administration:** it opens on the appliance, with the installed version, whether a newer release is out and the upgrade beside them. A failed release check is shown as a fault, with when it last looked and Check again. A running upgrade names its steps and counts up its time, and the page reloads once the new version answers.
- **Management cluster health:** problems come first, worst first, each with one remedy and any command on its own line. A cluster that does not answer says why and has Retry.
- **Management cluster settings:** they fold into a short summary with Edit, and Apply again and Retry sit beside the state they act on. A running apply shows its stages and how many resources it has changed, and the log is one click away.
- **State passphrase:** it shows whether one is set, with a button to set or remove it.
- **Runs API:** an apply or a removal reports its stages, and the upgrade view reports when releases were last checked and the upgrade's steps.
