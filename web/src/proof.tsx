import { useState } from "react";

import { errorMessage } from "./ui";

/** useSend makes one change at a time and keeps what went wrong. */
export function useSend(): {
  busy: boolean;
  error: string | undefined;
  send: (change: () => Promise<void>) => Promise<void>;
} {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const send = async (change: () => Promise<void>): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      await change();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };
  return { busy, error, send };
}
