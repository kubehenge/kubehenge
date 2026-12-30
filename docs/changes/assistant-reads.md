### Fixed

- **AI assistants:** a cluster spec now always hides passwords and keys and shows certificates. A spec with a hidden value is refused with the name of the setting.
- **AI assistants:** after an approved long-running change the assistant is told where to follow it. A call for pod logs that lacks the pod's namespace now asks for it.
- **Problem reports:** an assistant now says when cluster or node names could not be removed from a report.
