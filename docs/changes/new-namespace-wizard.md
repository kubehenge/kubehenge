### Changed

- **New namespace in the wizard:** a name that is taken or reserved is refused at the field with the reason, the same as through kubectl. A name typed for a new namespace is kept when you switch to another and back. Confirm says the namespace is new, Create shows making the namespace and then creating the cluster, and a refusal takes you back to the field. The cluster page and the list show the namespace.
