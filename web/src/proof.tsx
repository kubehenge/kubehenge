import { useState, type JSX } from "react";

import { ApiError } from "./api";
import { SignInDialog } from "./SignIn";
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

/**
 * useProof runs a call, and where the server wants a fresh sign-in, asks for one and runs it again.
 */
export function useProof(): { prove: <T>(call: () => Promise<T>) => Promise<T>; dialog: JSX.Element | null } {
  const [asking, setAsking] = useState<{ done: () => void; cancel: () => void }>();
  const prove = async <T,>(call: () => Promise<T>): Promise<T> => {
    try {
      return await call();
    } catch (err) {
      if (!(err instanceof ApiError) || err.code !== "sign-in-again") {
        throw err;
      }
      // oxlint-disable-next-line promise/avoid-new -- the dialog's buttons are what settle it
      await new Promise<void>((resolve, reject) => {
        setAsking({ done: resolve, cancel: () => reject(err) });
      });
      return call();
    }
  };
  const dialog =
    asking === undefined ? null : (
      <SignInDialog
        notice="Sign in again. An API token proves less than a password."
        onSignedIn={() => {
          setAsking(undefined);
          asking.done();
        }}
        onCancel={() => {
          setAsking(undefined);
          asking.cancel();
        }}
      />
    );
  return { prove, dialog };
}
