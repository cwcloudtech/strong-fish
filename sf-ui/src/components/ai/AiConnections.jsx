import { useCallback, useEffect, useRef, useState } from "react";
import { useLocation } from "react-router-dom";
import { toast } from "react-toastify";
import {
  FiArrowDown,
  FiArrowUp,
  FiEdit2,
  FiExternalLink,
  FiPlus,
  FiTrash2,
  FiUsers,
} from "react-icons/fi";

import AutocompleteInput from "../common/AutocompleteInput";
import Modal from "../common/Modal";
import MultiSelect from "../common/MultiSelect";
import Select from "../common/Select";
import toastOptions from "../../utils/toastOptions";
import { cwcloudSignupUrl } from "../../utils/cwcloudUrl";
import { ai as aiApi, search as searchApi } from "../../api/services";
import useToastError from "../../utils/useToast";
import { ErrorMessage } from "../common/Feedback";
import { useAuth } from "../../context/AuthContext";
import { useI18n } from "../../i18n/I18nContext";

/**
 * The member's connections to a language model, and who else may spend them.
 *
 * Deliberately the storage settings over again: an account holds a credential
 * and decides who else may use it. A coach paying for one key and letting
 * their athletes ask it questions is the same arrangement as a club sharing a
 * bucket, and a second shape for it would be a second thing to learn.
 */
export default function AiConnections() {
  const { t } = useI18n();
  const { user } = useAuth();
  const toastError = useToastError();
  const [connections, setConnections] = useState(null);
  const [providers, setProviders] = useState([]);
  const [busy, setBusy] = useState(false);
  // Which connection's form is open: an id, "new" while adding one, or null.
  // One at a time - two open key forms is two ways to lose track of which
  // account you are editing.
  const [editing, setEditing] = useState(null);
  const [sharing, setSharing] = useState(null);
  // Arriving from the assistant's "no subscription" dialog lands on
  // #ai-subscriptions: once the card has rendered, bring it into view.
  const location = useLocation();
  const card = useRef(null);

  const load = useCallback(async () => {
    try {
      setConnections(await aiApi.connections());
    } catch {
      setConnections([]);
    }
  }, []);

  useEffect(() => {
    load();
    aiApi.providers().then(setProviders).catch(() => setProviders([]));
  }, [load]);

  useEffect(() => {
    if (connections && location.hash === "#ai-subscriptions") {
      card.current?.scrollIntoView({ behavior: "smooth", block: "start" });
    }
  }, [connections, location.hash]);

  if (!connections) return null;

  // The member's own, in order. The ones shared with them follow in the list
  // and have no arrows: the owner decides where those sit.
  const mine = connections.filter((connection) => connection.ownerId === user?.id);

  // Moving one is a swap with its neighbour, sent as the whole order: the
  // API takes a list, so there is one way for the order to be wrong rather
  // than two. Only the member's own are moved - a connection somebody shared
  // with them sits in their list but is not theirs to order.
  const move = (connectionId, by) => {
    const ids = mine.map((connection) => connection.id);
    const from = ids.indexOf(connectionId);
    const to = from + by;
    if (from < 0 || to < 0 || to >= ids.length) return;
    [ids[from], ids[to]] = [ids[to], ids[from]];
    act(() => aiApi.reorderConnections(ids));
  };

  const act = async (run, message) => {
    setBusy(true);
    try {
      await run();
      await load();
      if (message) toast.success(message, toastOptions);
      setEditing(null);
    } catch (err) {
      toastError(err);
      // Handed back so a form can point at the field the error is about.
      return err;
    } finally {
      setBusy(false);
    }
    return null;
  };

  return (
    <div className="sf-card" id="ai-subscriptions" ref={card}>
      <h2>{t("ai.title")}</h2>
      <p className="sf-subtitle">{t("ai.subtitle")}</p>

      {connections.length === 0 ? (
        <p className="sf-muted">{t("ai.noConnections")}</p>
      ) : (
        <>
          {mine.length > 1 ? (
            <p className="sf-muted" style={{ fontSize: "0.85rem" }}>{t("ai.orderHelp")}</p>
          ) : null}
        <ul className="sf-list">
          {connections.map((connection) => {
            // Shared with me, not mine: it can be spent, never edited or
            // re-shared, so it is listed with its owner's name and no
            // controls at all.
            const own = connection.ownerId === user?.id;
            // Its place in the member's own order, for the arrows; -1 for a
            // connection somebody shared with them.
            const index = mine.findIndex((candidate) => candidate.id === connection.id);
            // The vendor's own name, from the provider catalogue: it is
            // branding rather than a translated string, and a copy of it in
            // three dictionaries would be a second list to keep in step.
            const label = providerLabel(providers, connection.provider);
            return (
              <li className="sf-list-item" key={connection.id} style={{ flexWrap: "wrap" }}>
                <div style={{ flex: 1, minWidth: 0 }}>
                  <strong>{connection.name || label}</strong>
                  <div className="sf-muted" style={{ fontSize: "0.85rem" }}>
                    {[
                      label,
                      connection.model,
                      own && index === 0 ? t("ai.first") : null,
                      own ? null : t("ai.sharedBy", { name: connection.ownerName }),
                    ]
                      .filter(Boolean)
                      .join(" · ")}
                  </div>
                </div>

                {own ? (
                  <div className="sf-row" style={{ gap: "0.25rem" }}>
                    <button
                      type="button"
                      className="sf-button-ghost sf-button-sm"
                      onClick={() => move(connection.id, -1)}
                      disabled={busy || index === 0}
                      aria-label={t("ai.moveUp")}
                      title={t("ai.moveUp")}
                    >
                      <FiArrowUp />
                    </button>
                    <button
                      type="button"
                      className="sf-button-ghost sf-button-sm"
                      onClick={() => move(connection.id, 1)}
                      disabled={busy || index === mine.length - 1}
                      aria-label={t("ai.moveDown")}
                      title={t("ai.moveDown")}
                    >
                      <FiArrowDown />
                    </button>
                    <button
                      type="button"
                      className="sf-button-ghost sf-button-sm"
                      onClick={() => setSharing(sharing === connection.id ? null : connection.id)}
                      aria-label={t("ai.shares")}
                      title={t("ai.shares")}
                    >
                      <FiUsers />
                    </button>
                    <button
                      type="button"
                      className="sf-button-ghost sf-button-sm"
                      onClick={() => setEditing(editing === connection.id ? null : connection.id)}
                      aria-label={t("common.edit")}
                      title={t("common.edit")}
                    >
                      <FiEdit2 />
                    </button>
                    <button
                      type="button"
                      className="sf-button-ghost sf-button-sm"
                      onClick={() => act(() => aiApi.clearConnection(connection.id), t("ai.cleared"))}
                      disabled={busy}
                      aria-label={t("ai.clear")}
                      title={t("ai.clear")}
                    >
                      <FiTrash2 />
                    </button>
                  </div>
                ) : (
                  <span className="sf-badge sf-badge-muted">{t("ai.role.user")}</span>
                )}

                {editing === connection.id ? (
                  <div style={{ flexBasis: "100%" }}>
                    <AiConnectionForm
                      connection={connection}
                      providers={providers}
                      busy={busy}
                      onCancel={() => setEditing(null)}
                      onSubmit={(payload) =>
                        act(() => aiApi.setConnection(connection.id, payload), t("ai.saved"))
                      }
                    />
                  </div>
                ) : null}

                {sharing === connection.id ? (
                  <div style={{ flexBasis: "100%" }}>
                    <AiShares connectionId={connection.id} />
                  </div>
                ) : null}
              </li>
            );
          })}
        </ul>
        </>
      )}

      {editing === "new" ? (
        <AiConnectionForm
          connection={null}
          providers={providers}
          busy={busy}
          onCancel={() => setEditing(null)}
          onSubmit={(payload) => act(() => aiApi.addConnection(payload), t("ai.saved"))}
        />
      ) : (
        <div className="sf-row" style={{ gap: "0.5rem", flexWrap: "wrap" }}>
          <button type="button" className="sf-button" onClick={() => setEditing("new")}>
            <FiPlus /> {t("ai.addConnection")}
          </button>
          <CwcloudSignupLink />
        </div>
      )}
    </div>
  );
}

/**
 * The connection form, for a new one or one being edited.
 *
 * The address is a field rather than a constant because that is the point:
 * picking Anthropic and then pointing it at a LiteLLM on the next machine is
 * the arrangement this was built for. Picking a provider fills the address and
 * the model in, so somebody who only has a key is one paste from done.
 */
function AiConnectionForm({ connection, providers, busy, onCancel, onSubmit }) {
  const { t } = useI18n();
  // The random half of the suggested name, minted once for this form: it must
  // not change under the member while they look at it, and two connections to
  // the same model have to be tellable apart.
  const [suffix] = useState(randomSuffix);
  const [form, setForm] = useState({
    name: connection?.name || "",
    provider: connection?.provider || providers[0]?.name || "",
    baseUrl: connection?.baseUrl || "",
    model: connection?.model || "",
    maxTokens: connection?.maxTokens ? String(connection.maxTokens) : "",
    token: "",
    // litellm-oidc-pkjwt only. The credentials and the P12 password are
    // write-only like the token: blank keeps what is stored.
    standard: connection?.oidc?.standard || "openai",
    tokenUrl: connection?.oidc?.tokenUrl || "",
    credentials: "",
    clientId: connection?.oidc?.clientId || "",
    keyId: connection?.oidc?.keyId || "",
    p12Password: "",
    scopes: connection?.oidc?.scopes || "",
    // Optional extra HTTP headers, every provider. Values are write-only like
    // the token: an existing row comes back with its name only, and a blank
    // value keeps the stored one.
    headers: (connection?.headers || []).map((header) => ({
      name: header.name,
      value: "",
      hasValue: Boolean(header.hasValue),
    })),
  });

  // Everything the form shows about a provider - its address, its models, what
  // its key looks like - comes from this row. The placeholders change with the
  // picker because they are that provider's own values, not a fixed example of
  // somebody else's.
  const defaults = providers.find((provider) => provider.name === form.provider);
  const oidc = defaults?.format === OIDC_FORMAT;
  const detected = detectOidcCredentials(form.credentials);

  // The headers modal, and the OIDC "Advanced configuration" panel: collapsed
  // unless the connection already has one of its optional values set, so a
  // stored value is never hidden by surprise.
  const [headersOpen, setHeadersOpen] = useState(false);
  const [advancedOpen, setAdvancedOpen] = useState(() => {
    const settings = connection?.oidc;
    const customTokens = connection?.maxTokens && connection.maxTokens !== DEFAULT_MAX_TOKENS;
    return Boolean(
      settings &&
        ((settings.standard && settings.standard !== "openai") ||
          settings.tokenUrl ||
          settings.clientId ||
          settings.keyId ||
          settings.p12PasswordSet ||
          settings.scopes ||
          customTokens)
    );
  });

  const set = (field) => (event) =>
    setForm((current) => ({ ...current, [field]: event.target.value }));

  // Switching provider rewrites the address and the model, unless the member
  // has typed their own: changing vendor and keeping the old vendor's URL is
  // never what was meant, but neither is losing a hand-typed gateway.
  const setProvider = (provider) =>
    setForm((current) => {
      const previous = providers.find((entry) => entry.name === current.provider);
      const next = providers.find((entry) => entry.name === provider);
      const kept = (value, was, now) => (value && value !== was ? value : now || "");
      return {
        ...current,
        provider,
        baseUrl: kept(current.baseUrl, previous?.defaultUrl, next?.defaultUrl),
        model: kept(current.model, previous?.defaultModel, next?.defaultModel),
      };
    });

  // What the name field offers, and what a blank one becomes: the model it
  // points at, plus the suffix. The API fills a blank name exactly this way,
  // so what the placeholder promised is what gets saved.
  const model = form.model.trim() || defaults?.defaultModel || "";
  const suggestedName = `${model || form.provider}-${suffix}`;

  const submit = async (event) => {
    event.preventDefault();
    const error = await onSubmit({
      name: form.name.trim() || suggestedName,
      provider: form.provider,
      baseUrl: form.baseUrl.trim() || defaults?.defaultUrl || "",
      model,
      // Blank, or anything that is not a positive number, leaves it to the API,
      // which fills in the default - so the member never has to know the number.
      maxTokens: Number.parseInt(form.maxTokens, 10) || 0,
      token: oidc ? "" : form.token.trim(),
      ...(oidc
        ? {
            oidc: {
              standard: form.standard,
              tokenUrl: form.tokenUrl.trim(),
              credentials: form.credentials.trim(),
              clientId: form.clientId.trim(),
              keyId: form.keyId.trim(),
              p12Password: form.p12Password,
              scopes: form.scopes.trim(),
            },
          }
        : {}),
      // Always sent, so removing the last row clears them; rows left
      // entirely blank are dropped rather than refused.
      headers: form.headers
        .filter((header) => header.name.trim() || header.value.trim())
        .map((header) => ({ name: header.name.trim(), value: header.value })),
    });
    // A refusal about the OIDC settings is about a field of the advanced
    // panel: open it so the member sees what to fix.
    if (oidc && error?.response?.data?.i18n_code === OIDC_ERROR_CODE) setAdvancedOpen(true);
  };

  const maxTokensField = (
    <div className="sf-field" style={{ flex: 1, minWidth: 180 }}>
      <label className="sf-label">{t("ai.maxTokens")}</label>
      <input
        className="sf-input"
        type="number"
        inputMode="numeric"
        min="1"
        step="256"
        value={form.maxTokens}
        onChange={set("maxTokens")}
        placeholder={String(DEFAULT_MAX_TOKENS)}
      />
      <p className="sf-muted" style={{ fontSize: "0.8rem" }}>{t("ai.maxTokensHelp")}</p>
    </div>
  );

  return (
    <form className="sf-card" style={{ marginTop: "0.8rem" }} onSubmit={submit}>
      <div className="sf-row" style={{ gap: "0.6rem", flexWrap: "wrap" }}>
        <div className="sf-field" style={{ flex: 1, minWidth: 180 }}>
          <label className="sf-label">{t("ai.name")}</label>
          <input
            className="sf-input"
            value={form.name}
            onChange={set("name")}
            placeholder={suggestedName || t("ai.namePlaceholder", { provider: defaults?.label || form.provider })}
          />
        </div>
        <div className="sf-field" style={{ flex: 1, minWidth: 180 }}>
          <label className="sf-label">{t("ai.providerLabel")}</label>
          <Select
            options={providers.map((provider) => ({ value: provider.name, label: provider.label }))}
            value={form.provider}
            onChange={setProvider}
          />
          <div style={{ marginTop: "0.4rem" }}>
            <CwcloudSignupLink small />
          </div>
        </div>
      </div>

      <div className="sf-row" style={{ gap: "0.6rem", flexWrap: "wrap" }}>
        <div className="sf-field" style={{ flex: 2, minWidth: 220 }}>
          <label className="sf-label">{t("ai.baseUrl")}</label>
          <input
            className="sf-input"
            value={form.baseUrl}
            onChange={set("baseUrl")}
            placeholder={defaults?.defaultUrl || "https://"}
          />
          <p className="sf-muted" style={{ fontSize: "0.8rem" }}>{t("ai.baseUrlHelp")}</p>
        </div>
        <div className="sf-field" style={{ flex: 1, minWidth: 180 }}>
          <label className="sf-label">{t("ai.model")}</label>
          {/* Suggestions, not a list of permitted values: a provider ships a
              model the day before the catalogue hears about it, and the API
              takes whatever is typed. */}
          <AutocompleteInput
            value={form.model}
            onChange={(model) => setForm((current) => ({ ...current, model }))}
            options={defaults?.models || []}
            placeholder={defaults?.defaultModel || ""}
          />
          <p className="sf-muted" style={{ fontSize: "0.8rem" }}>{t("ai.modelHelp")}</p>
        </div>
        {oidc ? null : maxTokensField}
      </div>

      {oidc ? (
        <>
          <div className="sf-field">
            <label className="sf-label">{t("ai.oidc.credentials")}</label>
            <textarea
              className="sf-input"
              rows={4}
              autoComplete="off"
              spellCheck={false}
              value={form.credentials}
              onChange={set("credentials")}
              placeholder={
                connection?.oidc?.credentialsSet ? t("ai.oidc.credentialsSet") : t("ai.oidc.credentialsPlaceholder")
              }
              style={{ fontFamily: "monospace", fontSize: "0.8rem" }}
            />
            <p className="sf-muted" style={{ fontSize: "0.8rem" }}>
              {form.credentials.trim()
                ? t(`ai.oidc.detected.${detected}`)
                : connection?.oidc?.credentialsSet
                  ? t("ai.tokenKeep")
                  : t("ai.oidc.credentialsHelp")}
            </p>
          </div>

          {/* Everything optional about the gateway: the credentials JSON
              usually carries the client ID, key ID, password and scopes. */}
          <details
            className="sf-field"
            open={advancedOpen}
            onToggle={(event) => setAdvancedOpen(event.currentTarget.open)}
          >
            <summary className="sf-label" style={{ cursor: "pointer" }}>{t("ai.advanced")}</summary>
            <div className="sf-row" style={{ gap: "0.6rem", flexWrap: "wrap" }}>
              <div className="sf-field" style={{ flex: 1, minWidth: 180 }}>
                <label className="sf-label">{t("ai.oidc.standard")}</label>
                <Select
                  options={[
                    { value: "openai", label: "OpenAI" },
                    { value: "anthropic", label: "Anthropic" },
                  ]}
                  value={form.standard}
                  onChange={(standard) => setForm((current) => ({ ...current, standard }))}
                />
                <p className="sf-muted" style={{ fontSize: "0.8rem" }}>{t("ai.oidc.standardHelp")}</p>
              </div>
              <div className="sf-field" style={{ flex: 2, minWidth: 220 }}>
                <label className="sf-label">{t("ai.oidc.tokenUrl")}</label>
                <input
                  className="sf-input"
                  value={form.tokenUrl}
                  onChange={set("tokenUrl")}
                  placeholder="https://"
                />
                <p className="sf-muted" style={{ fontSize: "0.8rem" }}>{t("ai.oidc.tokenUrlHelp")}</p>
              </div>
            </div>

            <div className="sf-row" style={{ gap: "0.6rem", flexWrap: "wrap" }}>
              <div className="sf-field" style={{ flex: 1, minWidth: 180 }}>
                <label className="sf-label">{t("ai.oidc.clientId")}</label>
                <input className="sf-input" value={form.clientId} onChange={set("clientId")} />
              </div>
              <div className="sf-field" style={{ flex: 1, minWidth: 180 }}>
                <label className="sf-label">{t("ai.oidc.keyId")}</label>
                <input className="sf-input" value={form.keyId} onChange={set("keyId")} />
              </div>
              <div className="sf-field" style={{ flex: 1, minWidth: 180 }}>
                <label className="sf-label">{t("ai.oidc.p12Password")}</label>
                <input
                  className="sf-input"
                  type="password"
                  autoComplete="off"
                  value={form.p12Password}
                  onChange={set("p12Password")}
                  placeholder={connection?.oidc?.p12PasswordSet ? t("ai.tokenSet") : ""}
                />
              </div>
            </div>
            <p className="sf-muted" style={{ fontSize: "0.8rem", marginTop: 0 }}>{t("ai.oidc.idsHelp")}</p>

            <div className="sf-field">
              <label className="sf-label">{t("ai.oidc.scopes")}</label>
              <input className="sf-input" value={form.scopes} onChange={set("scopes")} />
              <p className="sf-muted" style={{ fontSize: "0.8rem" }}>{t("ai.oidc.scopesHelp")}</p>
            </div>
            <div className="sf-row" style={{ gap: "0.6rem", flexWrap: "wrap" }}>
              {maxTokensField}
            </div>
          </details>
        </>
      ) : (
      <div className="sf-field">
        <label className="sf-label">{t("ai.token")}</label>
        <input
          className="sf-input"
          type="password"
          autoComplete="off"
          value={form.token}
          onChange={set("token")}
          placeholder={connection?.hasToken ? t("ai.tokenSet") : defaults?.keyHint || ""}
        />
        <p className="sf-muted" style={{ fontSize: "0.8rem" }}>
          {connection?.hasToken ? t("ai.tokenKeep") : t("ai.tokenHelp")}
        </p>
      </div>
      )}

      {/* Extra headers, every provider: edited in a modal, saved with the
          subscription. */}
      <div className="sf-field">
        <button type="button" className="sf-button-ghost" onClick={() => setHeadersOpen(true)}>
          {t("ai.headers.button", { count: form.headers.length })}
        </button>
      </div>
      {headersOpen ? (
        <AiHeadersModal
          headers={form.headers}
          onApply={(headers) => {
            setForm((current) => ({ ...current, headers }));
            setHeadersOpen(false);
          }}
          onClose={() => setHeadersOpen(false)}
        />
      ) : null}

      <div className="sf-row" style={{ gap: "0.5rem" }}>
        <button className="sf-button" type="submit" disabled={busy}>
          {t("common.save")}
        </button>
        <button className="sf-button-ghost" type="button" onClick={onCancel}>
          {t("common.cancel")}
        </button>
      </div>
    </form>
  );
}

/** The catalogue format of the OIDC (private_key_jwt) gateway provider. */
const OIDC_FORMAT = "litellm-oidc-pkjwt";

/** The API's refusal of a connection's OIDC settings. */
const OIDC_ERROR_CODE = "errors.invalidAiOidc";

/** What the API gives a subscription that names no answer-length ceiling. */
const DEFAULT_MAX_TOKENS = 4096;

/** How many extra headers a subscription may carry (the API's limit too). */
const MAX_HEADERS = 20;

/**
 * The extra headers of a subscription, edited on a copy: OK hands the rows
 * back to the form (saved with the subscription), Cancel drops the changes.
 * Values are write-only: a stored one shows as "leave blank to keep".
 */
function AiHeadersModal({ headers, onApply, onClose }) {
  const { t } = useI18n();
  const [rows, setRows] = useState(() => headers.map((header) => ({ ...header })));

  const setRow = (index, field) => (event) =>
    setRows((current) =>
      current.map((row, i) => (i === index ? { ...row, [field]: event.target.value } : row))
    );

  return (
    <Modal
      title={t("ai.headers.title")}
      onClose={onClose}
      wide
      actions={
        <>
          <button type="button" className="sf-button sf-button-secondary" onClick={onClose}>
            {t("common.cancel")}
          </button>
          <button type="button" className="sf-button" onClick={() => onApply(rows)}>
            {t("ai.headers.ok")}
          </button>
        </>
      }
    >
      <p className="sf-muted" style={{ fontSize: "0.8rem", marginTop: 0 }}>{t("ai.headers.help")}</p>
      {rows.length ? (
        <table style={{ width: "100%", borderCollapse: "collapse" }}>
          <thead>
            <tr>
              <th className="sf-label" style={{ textAlign: "start" }}>{t("ai.headers.name")}</th>
              <th className="sf-label" style={{ textAlign: "start" }}>{t("ai.headers.value")}</th>
              <th aria-hidden="true" />
            </tr>
          </thead>
          <tbody>
            {rows.map((row, index) => (
              <tr key={index}>
                <td style={{ padding: "0.2rem 0.4rem 0.2rem 0" }}>
                  <input
                    className="sf-input"
                    value={row.name}
                    onChange={setRow(index, "name")}
                    aria-label={t("ai.headers.name")}
                    autoComplete="off"
                    spellCheck={false}
                  />
                </td>
                <td style={{ padding: "0.2rem 0.4rem 0.2rem 0" }}>
                  <input
                    className="sf-input"
                    type="password"
                    autoComplete="off"
                    value={row.value}
                    onChange={setRow(index, "value")}
                    placeholder={row.hasValue ? t("ai.headers.valueKeep") : ""}
                    aria-label={t("ai.headers.value")}
                  />
                </td>
                <td style={{ width: "1%" }}>
                  <button
                    type="button"
                    className="sf-button-ghost"
                    onClick={() => setRows((current) => current.filter((_, i) => i !== index))}
                    aria-label={t("ai.headers.remove")}
                    title={t("ai.headers.remove")}
                  >
                    <FiTrash2 />
                  </button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      ) : (
        <p className="sf-muted">{t("ai.headers.none")}</p>
      )}
      <button
        type="button"
        className="sf-button-ghost"
        style={{ marginTop: "0.5rem" }}
        disabled={rows.length >= MAX_HEADERS}
        onClick={() => setRows((current) => [...current, { name: "", value: "", hasValue: false }])}
      >
        <FiPlus /> {t("ai.headers.add")}
      </button>
    </Modal>
  );
}

/** Base64 to a binary string, ignoring whitespace; null when it is not base64. */
function fromBase64(value) {
  try {
    return window.atob(value.replace(/\s+/g, ""));
  } catch {
    return null;
  }
}

/**
 * What the pasted OIDC credentials look like - "json", "p12", "pem" or
 * "invalid" - for the hint under the textarea. The same rules the API applies
 * on save, which has the last word (it also checks the P12 password).
 */
export function detectOidcCredentials(raw) {
  const value = (raw || "").trim();
  if (!value) return "invalid";
  const isJson = (text) => {
    if (!text || !text.trim().startsWith("{")) return false;
    try {
      return typeof JSON.parse(text) === "object";
    } catch {
      return false;
    }
  };
  if (isJson(value)) return "json";
  if (value.includes("-----BEGIN ")) return "pem";
  const decoded = fromBase64(value);
  if (decoded === null) return "invalid";
  if (isJson(decoded)) return "json";
  if (decoded.includes("-----BEGIN ")) return "pem";
  if (decoded.charCodeAt(0) === 0x30) return "p12";
  const inner = fromBase64(decoded);
  if (inner !== null && inner.charCodeAt(0) === 0x30) return "p12";
  return "invalid";
}

/** Who else may put questions through this connection. */
function AiShares({ connectionId }) {
  const { t } = useI18n();
  const toastError = useToastError();
  const [grants, setGrants] = useState(null);
  const [userIds, setUserIds] = useState([]);
  const [members, setMembers] = useState([]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState(null);

  useEffect(() => {
    aiApi.shares(connectionId).then(setGrants).catch(setError);
    searchApi
      .members({ size: 100 })
      .then((page) => setMembers(page?.results || []))
      .catch(() => setMembers([]));
  }, [connectionId]);

  const share = async () => {
    setBusy(true);
    setError(null);
    try {
      let latest = grants;
      // One request per person: granting is rare, and a partial failure then
      // names who it failed for.
      for (const userId of userIds) {
        latest = await aiApi.share(connectionId, userId);
      }
      setGrants(latest);
      setUserIds([]);
      toast.success(t("ai.shared"), toastOptions);
    } catch (err) {
      toastError(err);
    } finally {
      setBusy(false);
    }
  };

  const revoke = async (userId) => {
    setBusy(true);
    try {
      await aiApi.unshare(connectionId, userId);
      setGrants(await aiApi.shares(connectionId));
    } catch (err) {
      toastError(err);
    } finally {
      setBusy(false);
    }
  };

  const shared = (grants || []).filter((grant) => grant.role !== "owner");
  const available = members.filter((member) => !(grants || []).some((grant) => grant.userId === member.id));

  return (
    <div className="sf-card" style={{ marginTop: "0.8rem" }}>
      <h3 style={{ marginTop: 0 }}>{t("ai.shares")}</h3>
      <p className="sf-muted" style={{ marginTop: 0 }}>{t("ai.sharesHelp")}</p>

      {shared.length === 0 ? (
        <p className="sf-muted">{t("ai.noShares")}</p>
      ) : (
        <ul className="sf-list">
          {shared.map((grant) => (
            <li className="sf-list-item" key={grant.userId}>
              <div style={{ flex: 1, minWidth: 0 }}>
                <strong>{grant.name}</strong>
                {grant.handle ? <div className="sf-muted">@{grant.handle}</div> : null}
              </div>
              <span className="sf-badge sf-badge-muted">{t("ai.role.user")}</span>
              <button
                type="button"
                className="sf-button-ghost sf-button-sm"
                onClick={() => revoke(grant.userId)}
                disabled={busy}
                aria-label={t("ai.unshare")}
                title={t("ai.unshare")}
              >
                <FiTrash2 />
              </button>
            </li>
          ))}
        </ul>
      )}

      <div className="sf-row" style={{ gap: "0.5rem", alignItems: "flex-end", flexWrap: "wrap" }}>
        <div className="sf-field" style={{ flex: 2, minWidth: 220, margin: 0 }}>
          <label className="sf-label">{t("ai.shareWith")}</label>
          <MultiSelect
            options={available.map((member) => ({
              value: member.id,
              label: `${member.name} ${member.surname}`.trim() || member.handle,
            }))}
            selected={userIds}
            onChange={setUserIds}
            placeholder={t("ai.pickMembers")}
          />
        </div>
        <button type="button" className="sf-button" onClick={share} disabled={busy || userIds.length === 0}>
          {t("ai.shareAction")}
        </button>
      </div>

      <ErrorMessage error={error} />
    </div>
  );
}

/**
 * "Create a CWCloud account": the CWCloud console's signup page, in a new tab.
 *
 * Offered beside the provider picker because CWCloud is the first provider in
 * it, and somebody choosing it without an account needs somewhere to get the
 * key the form then asks for.
 */
function CwcloudSignupLink({ small = false }) {
  const { t } = useI18n();
  const { config } = useAuth();
  return (
    <a
      className={`sf-button sf-button-secondary${small ? " sf-button-sm" : ""}`}
      href={cwcloudSignupUrl(config)}
      target="_blank"
      rel="noreferrer"
    >
      <FiExternalLink /> {t("ai.createCwcloudAccount")}
    </a>
  );
}

/**
 * A provider's display name, from the catalogue the server serves.
 *
 * Falls back to the stored name for a connection whose provider has since
 * been taken out of the table: it still works, and showing "deepseek" is
 * better than showing nothing.
 */
export function providerLabel(providers, name) {
  return providers.find((provider) => provider.name === name)?.label || name;
}

/**
 * Eight random characters, the tail of a connection's suggested name.
 *
 * Not an id and not a secret - it exists so "claude-sonnet-5-5" twice over
 * reads as two different connections in a menu.
 */
function randomSuffix() {
  const bytes = new Uint8Array(4);
  // crypto is there in every browser this app supports; the fallback is for
  // a test renderer, where a readable name matters more than randomness.
  if (window.crypto?.getRandomValues) {
    window.crypto.getRandomValues(bytes);
  } else {
    for (let index = 0; index < bytes.length; index += 1) {
      bytes[index] = Math.floor(Math.random() * 256);
    }
  }
  return Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join("");
}
