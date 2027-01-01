import type { JSX } from "react";

import { type SetupForm, type SetupField, type SetupStep, advancedFields } from "./setup-form";

export interface FieldsProps {
  form: SetupForm;
  set: <K extends keyof SetupForm>(k: K, v: SetupForm[K]) => void;
  shown: (k: SetupField) => string | undefined;
}

export function FieldError({ message }: { message: string | undefined }): JSX.Element | null {
  return message === undefined ? null : <p className="field-error">{message}</p>;
}

export const advancedProblem = (shown: FieldsProps["shown"], step: SetupStep): boolean =>
  advancedFields[step].some((k) => shown(k) !== undefined);
