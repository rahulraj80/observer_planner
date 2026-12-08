// SandholdSecrets.tsx - the Org secrets section of Terminals > Sandboxes: the
// web twin of `observer sandbox secrets ls|set|rm`. A secret is added with
// the hosts it is for: a sandbox sees a placeholder and the node puts the
// real value in only on requests to those hosts. The value goes straight to
// the node through the daemon and is never shown again, here or anywhere.
// Setting and deleting are for org admins, and only a person does them: the
// daemon (and guard rule R-165) refuse a request an AI agent sent.

import { useCallback, useEffect, useState } from "react";
import { Plus, RefreshCw, Trash2 } from "lucide-react";
import { Button, ConfirmButton, Input } from "@/components/primitives";
import { apiReason } from "@/lib/api";
import { PLAIN_SECRET_WARNING, SECRETS_PATH, secretWords, type Secret, type SecretsReply } from "@/lib/sandholdProfiles";
import {
  SANDHOLD_SECRET_RM_PATH,
  SANDHOLD_SECRET_SET_PATH,
  getConfirmed,
  postSandboxTwin,
  splitHosts,
  type SandholdSecretSetReply,
} from "@/lib/cliTwinsSandbox";

export function SandholdSecrets() {
  const [secrets, setSecrets] = useState<Secret[] | null>(null);
  const [name, setName] = useState("");
  const [hosts, setHosts] = useState("");
  const [plain, setPlain] = useState(false);
  const [value, setValue] = useState("");
  const [busy, setBusy] = useState("");
  const [err, setErr] = useState("");
  const [note, setNote] = useState("");

  const load = useCallback(async () => {
    try {
      setSecrets((await getConfirmed<SecretsReply>(SECRETS_PATH)).secrets ?? []);
    } catch (e) {
      setErr(apiReason(e));
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  async function save() {
    setBusy("set");
    setErr("");
    setNote("");
    try {
      const out = await postSandboxTwin<SandholdSecretSetReply>(SANDHOLD_SECRET_SET_PATH, {
        name: name.trim(),
        hosts: plain ? [] : splitHosts(hosts),
        plain,
        value,
      });
      setNote(`Saved ${out.secret.name}: ${secretWords({ hosts: out.secret.hosts ?? [], bound: out.secret.bound })}.${out.secret.warning ? ` ${out.secret.warning}` : ""}`);
      setName("");
      setHosts("");
      setPlain(false);
      void load();
    } catch (e) {
      setErr(apiReason(e));
    } finally {
      // The value never stays in the page, saved or not.
      setValue("");
      setBusy("");
    }
  }

  async function remove(n: string) {
    setBusy(`rm:${n}`);
    setErr("");
    setNote("");
    try {
      await postSandboxTwin(SANDHOLD_SECRET_RM_PATH, { name: n });
      setNote(`Deleted ${n}.`);
      void load();
    } catch (e) {
      setErr(apiReason(e));
    } finally {
      setBusy("");
    }
  }

  return (
    <div className="space-y-3 p-1 text-[12px]" data-testid="sandhold-secrets">
      {err && (
        <p className="text-danger" role="alert">
          {err}
        </p>
      )}
      {note && <p className="text-fg-2">{note}</p>}
      <div className="flex items-center justify-between">
        <p className="text-[11px] text-fg-3">Values are never shown. Org admins set and delete secrets.</p>
        <Button size="sm" variant="secondary" iconLeft={RefreshCw} onClick={() => void load()}>
          refresh
        </Button>
      </div>
      {secrets && secrets.length === 0 && <p className="text-fg-3">No secrets yet.</p>}
      {secrets && secrets.length > 0 && (
        <ul className="divide-y divide-line-1 rounded-2 border border-line-1">
          {secrets.map((s) => (
            <li key={s.name} className="flex items-center justify-between gap-2 px-2 py-1">
              <span>
                <span className="font-mono text-fg-1">{s.name}</span>
                <span className="ml-2 text-[11px] text-fg-3">{secretWords(s)}</span>
              </span>
              <ConfirmButton
                size="sm"
                variant="secondary"
                iconLeft={Trash2}
                loading={busy === `rm:${s.name}`}
                confirmLabel="Delete?"
                armedNote="Profiles that link it refuse to start until it is set again or unlinked."
                onConfirm={() => void remove(s.name)}
              >
                Delete
              </ConfirmButton>
            </li>
          ))}
        </ul>
      )}

      <form
        className="space-y-2 rounded-2 border border-line-1 p-2"
        autoComplete="off"
        onSubmit={(e) => {
          e.preventDefault();
          void save();
        }}
      >
        <p className="font-medium text-fg-1">Add or replace a secret</p>
        <div className="flex flex-wrap items-end gap-2">
          <Input label="Name" value={name} mono placeholder="GH_TOKEN" onChange={(e) => setName(e.target.value)} className="w-44" />
          <Input
            label="Hosts it is for"
            value={hosts}
            mono
            disabled={plain}
            placeholder="api.github.com *.example.com"
            onChange={(e) => setHosts(e.target.value)}
            className="w-72"
          />
          <Input
            label="Value"
            type="password"
            autoComplete="new-password"
            value={value}
            onChange={(e) => setValue(e.target.value)}
            className="w-56"
          />
        </div>
        <label className="flex items-start gap-2 text-[11px] text-fg-2">
          <input type="checkbox" checked={plain} onChange={(e) => setPlain(e.target.checked)} />
          <span>Plain: the sandbox gets the real value (only if code in it must read it).</span>
        </label>
        {plain && <p className="text-[11px] text-warn">{PLAIN_SECRET_WARNING}</p>}
        <Button
          type="submit"
          size="sm"
          variant="primary"
          iconLeft={Plus}
          loading={busy === "set"}
          disabled={!name.trim() || !value || (!plain && splitHosts(hosts).length === 0)}
        >
          Save secret
        </Button>
      </form>
    </div>
  );
}
