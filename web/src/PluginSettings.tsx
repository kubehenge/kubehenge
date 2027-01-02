import { useId, useState, type JSX } from "react";

import { api } from "./api";
import { clusterPath } from "./cluster-paths";
import { CredentialField } from "./CredentialField";
import type { ClusterRef, Cluster, Plugin, PluginList, SettingsSchema } from "./types";
import { Dialog, ErrorBox, Field, Info, ReadError, Skeleton, filled, pollIdle, useChange, usePoll } from "./ui";
import { record, text, texts } from "./values";

export type Settings = Record<string, unknown>;

const credentialName = /^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$/u;

const secretKeys = [
  { key: "secret", label: "Secret", optional: true },
  { key: "username", label: "User name", plain: true, optional: true },
  { key: "password", label: "Password", optional: true },
  { key: "token", label: "Token", optional: true },
];

export const addonPlugins = (list: PluginList | undefined): Plugin[] =>
  list?.plugins.filter((p) => p.outside === true && p.addon === true) ?? [];

export const dashboardPlugins = (list: PluginList | undefined): Plugin[] =>
  addonPlugins(list).filter((p) => p.dashboard !== undefined);

export const withoutDashboards = <T,>(chosen: Record<string, T>, dashboards: Plugin[]): Record<string, T> =>
  Object.fromEntries(Object.entries(chosen).filter(([k]) => !dashboards.some((p) => p.name === k)));

const without = (value: Settings, key: string): Settings =>
  Object.fromEntries(Object.entries(value).filter(([k]) => k !== key));

interface SettingProps {
  name: string;
  schema: SettingsSchema;
  value: unknown;
  onChange: (v: unknown) => void;
  cluster?: ClusterRef | undefined;
}

export function SettingsFields({
  schema,
  value,
  onChange,
  cluster,
}: {
  schema: SettingsSchema | undefined;
  value: Settings;
  onChange: (v: Settings) => void;
  cluster?: ClusterRef | undefined;
}): JSX.Element {
  return (
    <>
      {Object.entries(schema?.properties ?? {}).map(([name, property]) => (
        <Setting
          key={name}
          name={property.title ?? name}
          schema={property}
          value={value[name]}
          cluster={cluster}
          onChange={(v) => {
            onChange(v === undefined ? without(value, name) : { ...value, [name]: v });
          }}
        />
      ))}
    </>
  );
}

function Setting(props: SettingProps): JSX.Element {
  const { name, schema, value, onChange, cluster } = props;
  if (schema["x-kubehenge-secret"] === true) {
    return <SecretSetting name={name} schema={schema} value={value} onChange={onChange} cluster={cluster} />;
  }
  if (schema.properties !== undefined) {
    return (
      <fieldset className="group">
        <legend>{name}</legend>
        <SettingsFields schema={schema} value={record(value)} onChange={onChange} cluster={cluster} />
      </fieldset>
    );
  }
  if (schema.type === "boolean") {
    return <BooleanSetting name={name} schema={schema} value={value} onChange={onChange} />;
  }
  return <ValueSetting name={name} schema={schema} value={value} onChange={onChange} />;
}

function BooleanSetting({ name, schema, value, onChange }: SettingProps): JSX.Element {
  return (
    <>
      <label className="check">
        <input
          type="checkbox"
          checked={(value ?? schema.default) === true}
          onChange={(e) => onChange(e.target.checked)}
        />{" "}
        {name}
      </label>
      {filled(schema.description) && <Info about={name}>{schema.description}</Info>}
    </>
  );
}

const numeric = (schema: SettingsSchema): boolean => schema.type === "integer" || schema.type === "number";

const listed = (v: unknown): string => (texts(v) ?? []).join(", ");

const itemsOf = (typed: string): string[] =>
  typed
    .split(",")
    .map((t) => t.trim())
    .filter((t) => t !== "");

function typedValue(schema: SettingsSchema, typed: string): unknown {
  if (typed === "") {
    return undefined;
  }
  if (schema.enum !== undefined) {
    return schema.enum.find((choice) => String(choice) === typed);
  }
  return numeric(schema) ? Number(typed) : typed;
}

const scalar = (v: unknown): string =>
  typeof v === "string" || typeof v === "number" || typeof v === "boolean" ? String(v) : "";

function ValueSetting({ name, schema, value, onChange }: SettingProps): JSX.Element {
  const [typed, setTyped] = useState(listed(value));
  const preset = scalar(schema.default);
  const list = schema.type === "array" && schema.items?.type === "string";
  const shown = scalar(value);
  if (schema.type === "object" || (schema.type === "array" && !list)) {
    return <p className="hint">{name}: set it with kubectl</p>;
  }
  return (
    <Field label={name} info={schema.description}>
      {(id) => {
        if (schema.enum !== undefined) {
          return (
            <select id={id} value={shown} onChange={(e) => onChange(typedValue(schema, e.target.value))}>
              <option value="">{preset === "" ? "Not set" : `Default (${preset})`}</option>
              {schema.enum.map((choice) => (
                <option key={String(choice)} value={String(choice)}>
                  {String(choice)}
                </option>
              ))}
            </select>
          );
        }
        if (list) {
          return (
            <input
              id={id}
              value={typed}
              placeholder="Comma separated"
              onChange={(e) => {
                setTyped(e.target.value);
                const items = itemsOf(e.target.value);
                onChange(items.length === 0 ? undefined : items);
              }}
            />
          );
        }
        return (
          <input
            id={id}
            type={numeric(schema) ? "number" : "text"}
            value={shown}
            placeholder={preset}
            spellCheck={false}
            onChange={(e) => onChange(typedValue(schema, e.target.value))}
          />
        );
      }}
    </Field>
  );
}

function SecretSetting({ name, schema, value, onChange, cluster }: SettingProps): JSX.Element {
  const id = useId();
  const stored = text(value) ?? "";
  return (
    <>
      <Field label={name} hint="Name of a stored credential" info={schema.description}>
        {(field) => (
          <input
            id={field}
            list={id}
            value={stored}
            spellCheck={false}
            onChange={(e) => onChange(e.target.value === "" ? undefined : e.target.value)}
          />
        )}
      </Field>
      {cluster !== undefined && credentialName.test(stored) && (
        <CredentialField label="Stored credential" purpose={`plugin-${stored}`} cluster={cluster} keys={secretKeys} />
      )}
    </>
  );
}

export function DashboardLink({ cluster: c }: { cluster: Cluster }): JSX.Element | null {
  const dashboards = dashboardPlugins(usePoll(api.plugins, pollIdle).data);
  const chosen = record(c.variables["plugins"]);
  return c.available && dashboards.some((p) => chosen[p.name] !== undefined) ? (
    <a
      className="button"
      href={`${clusterPath(c.namespace, c.name)}/dashboard`}
      target="_blank"
      rel="noopener noreferrer"
    >
      Open dashboard
    </a>
  ) : null;
}

export function PluginDialog({
  name,
  cluster: c,
  onClose,
}: {
  name: string;
  cluster: Cluster;
  onClose: () => void;
}): JSX.Element {
  const read = usePoll(api.plugins, pollIdle);
  const plugin = addonPlugins(read.data).find((p) => p.name === name);
  const chosen = record(c.variables["plugins"]);
  const [settings, setSettings] = useState<Settings>(record(record(chosen[name])["settings"]));
  const { busy, error, send } = useChange(c, onClose);
  const dashboard = plugin?.dashboard !== undefined;
  const replacesHeadlamp = dashboard && record(c.variables["headlamp"])["enabled"] === true;
  const kept = dashboard ? withoutDashboards(chosen, dashboardPlugins(read.data)) : chosen;
  return (
    <Dialog
      title={plugin?.title ?? name}
      onClose={onClose}
      onSubmit={() => {
        void send({
          variables: {
            plugins: { ...kept, [name]: { settings } },
            ...(replacesHeadlamp ? { headlamp: { enabled: false } } : {}),
          },
        });
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={busy}>
            Save
          </button>
        </>
      }
    >
      <ReadError read={read} />
      {replacesHeadlamp && <p>Switches Headlamp off</p>}
      {plugin === undefined && read.data === undefined && <Skeleton rows={2} />}
      {plugin !== undefined && plugin.schema?.properties === undefined && <p>This plugin has no settings</p>}
      <SettingsFields
        schema={plugin?.schema}
        value={settings}
        onChange={setSettings}
        cluster={{ namespace: c.namespace, name: c.name }}
      />
      <ErrorBox message={error} />
    </Dialog>
  );
}

export function PluginChoices({
  chosen,
  onChange,
}: {
  chosen: Record<string, Settings>;
  onChange: (v: Record<string, Settings>) => void;
}): JSX.Element {
  const offered = addonPlugins(usePoll(api.plugins, pollIdle).data).filter((p) => p.dashboard === undefined);
  if (offered.length === 0) {
    return <span hidden />;
  }
  return (
    <div className="addon-cards">
      {offered.map((p) => {
        const settings = chosen[p.name];
        return (
          <div className={settings === undefined ? "addon-card" : "addon-card chosen"} key={p.name}>
            <label className="check">
              <input
                type="checkbox"
                checked={settings !== undefined}
                onChange={(e) =>
                  onChange(
                    e.target.checked
                      ? { ...chosen, [p.name]: {} }
                      : Object.fromEntries(Object.entries(chosen).filter(([k]) => k !== p.name)),
                  )
                }
              />{" "}
              Install {p.title}
            </label>
            {filled(p.description) && <Info about={p.title}>{p.description}</Info>}
            {settings !== undefined && (
              <SettingsFields
                schema={p.schema}
                value={settings}
                onChange={(v) => onChange({ ...chosen, [p.name]: v })}
              />
            )}
          </div>
        );
      })}
    </div>
  );
}
