import type { JSX } from "react";

import type { StorageClassRow } from "./create-form";
import { Head } from "./NodeSettings";
import type { Storage } from "./types";
import { Field } from "./ui";

/** StorageClassesField edits the cluster's StorageClasses beside the default one. */
export function StorageClassesField({
  rows,
  storages,
  error,
  onChange,
}: {
  rows: StorageClassRow[];
  storages: Storage[];
  error: string | undefined;
  onChange: (rows: StorageClassRow[]) => void;
}): JSX.Element {
  const edit = (i: number, change: Partial<StorageClassRow>): void =>
    onChange(rows.map((row, j) => (j === i ? { ...row, ...change } : row)));
  return (
    <details className="advanced" open={error === undefined ? undefined : true}>
      <summary>Storage classes</summary>
      <Field label="Extra classes" error={error}>
        {() => (
          <div className="node-rows">
            {rows.length > 0 && <Head parts={["Name", "Storage"]} />}
            {rows.map((row, i) => (
              // oxlint-disable-next-line react/no-array-index-key -- rows are edited in place
              <fieldset key={i} aria-label={`Class ${i + 1}`} className="bare node-row">
                <input aria-label="Name" value={row.name} onChange={(e) => edit(i, { name: e.target.value.trim() })} />
                <select aria-label="Storage" value={row.storage} onChange={(e) => edit(i, { storage: e.target.value })}>
                  <option value="" disabled>
                    Choose…
                  </option>
                  {storages.map((s) => (
                    <option key={s.storage} value={s.storage}>
                      {s.storage}
                    </option>
                  ))}
                </select>
                <button
                  type="button"
                  aria-label={`Remove class ${i + 1}`}
                  onClick={() => onChange(rows.filter((_, j) => j !== i))}
                >
                  Remove
                </button>
              </fieldset>
            ))}
            <button type="button" onClick={() => onChange([...rows, { name: "", storage: "" }])}>
              Add class
            </button>
          </div>
        )}
      </Field>
    </details>
  );
}
