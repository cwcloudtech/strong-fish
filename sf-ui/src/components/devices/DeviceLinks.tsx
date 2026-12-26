import { useCallback, useEffect, useRef, useState, type CSSProperties } from "react";
import { useSearchParams } from "react-router-dom";
import { FiCpu, FiLink, FiRefreshCw, FiSlash, FiTrash2 } from "icons";
import ReactMarkdown from "react-markdown";

import { ai as aiApi, devices as devicesApi } from "../../api/services";
import ExportMenu from "../programs/ExportMenu";
import downloadBlob from "../../utils/downloadBlob";
import longDate from "../../utils/longDate";
import { ConfirmModal } from "../common/Modal";
import AskButton from "../ai/AskButton";
import useToastError, { useReauthToast, isReauthorizeError } from "../../utils/useToast";
import { DebugConsole, ErrorMessage, Spinner } from "../common/Feedback";
import { useI18n } from "../../i18n/I18nContext";
import { useAuth } from "../../context/AuthContext";
import { estimateEffort, formatEffort, isRir, lastRepVelocity } from "../../utils/effort";

/** The windows the API offers, in the order they widen. */
const RANGES = ["24h", "48h", "week", "14d", "month", "90d"];

/** Ranges wide enough for a daily average to mean anything. */
const AVERAGED = new Set(["week", "14d", "month", "90d"]);

/**
 * How a day's count reads at a glance, on the usual walking scale.
 *
 * Applied to a day, never to a sum: ninety days of walking adds up to a number
 * that would sit in the top band whatever the member actually did, which is
 * the opposite of what colouring it is for. So the bars are coloured by their
 * own day, and the headline only when it is itself a daily figure - today's
 * count, or the average per 24h.
 */
function stepTone(steps) {
  if (steps < 6000) return "sf-steps-low";
  if (steps < 10000) return "sf-steps-fair";
  if (steps < 15000) return "sf-steps-good";
  return "sf-steps-high";
}

/** Every outcome the API's callback can redirect back with. */
const OUTCOMES = new Set([
  "connected",
  "denied",
  "not_linked",
  "invalid_state",
  "missing_code",
  "unavailable",
  "exchange_failed",
  "account_failed",
  "store_failed",
]);

// translate() falls back to the key itself for an unknown one, which would put
// "devices.outcome.something" on screen; a status this build does not know
// about reads as a plain failure instead.
function outcomeMessage(t, outcome) {
  return t(OUTCOMES.has(outcome) ? `devices.outcome.${outcome}` : "devices.outcome.exchange_failed");
}

/**
 * A member's connected health accounts, and what they counted.
 *
 * Steps are read rather than stored: StrongFish is not a step tracker, and a
 * copy of somebody's daily counts would be a second source of truth to keep in
 * sync with the watch that actually recorded them.
 *
 * The connection itself is made in a browser tab at the provider, so this
 * screen is also where the member comes back to - the API's callback redirects
 * here with the outcome in the query string, since the window that consented
 * belongs to Google, not to this app.
 */
// userId, when given, turns this into a read-only view of another member's
// fitness data on their profile - a coach or nutritionist of a shared club, or
// anyone when the member made it public. The data panels, the export and the AI
// reading show the athlete's; the account controls that connect and disconnect
// providers are the member's own and are hidden.
export default function DeviceLinks({ userId, canGenerate = true }: { userId?: any; canGenerate?: boolean }) {
  const { t, locale } = useI18n();
  const member = userId || undefined;
  const readOnly = Boolean(member);
  const [connections, setConnections] = useState(null);
  const [error, setError] = useState(null);
  const [busy, setBusy] = useState("");
  const [exporting, setExporting] = useState(false);
  // The steps/heart window is owned here, not inside the data panel, so the one
  // export button at the top sends the same range the chart below it shows.
  const [range, setRange] = useState("week");
  const [params, setParams] = useSearchParams();

  const outcome = params.get("device") ? params.get("status") : "";

  const exportAll = async (format) => {
    setExporting(true);
    setError(null);
    try {
      const blob = await devicesApi.exportAll({ format, range, locale, userId: member });
      downloadBlob(blob, `fitness-data.${format}`);
    } catch (err) {
      setError(err);
    } finally {
      setExporting(false);
    }
  };

  const load = useCallback(async () => {
    try {
      setConnections(await devicesApi.list(member));
    } catch (err) {
      setError(err);
      setConnections([]);
    }
  }, [member]);

  useEffect(() => {
    load();
  }, [load]);

  // The outcome is read once and then taken out of the URL, or it would be
  // reported again on every later visit to this page.
  const dismiss = () => {
    params.delete("device");
    params.delete("status");
    setParams(params, { replace: true });
  };

  const connect = async (provider) => {
    setBusy(provider);
    setError(null);
    try {
      const { url } = await devicesApi.authorizeUrl(provider);
      // Same tab: the member is leaving to consent and the provider sends
      // them back here. A popup would be blocked as often as not.
      window.location.href = url;
    } catch (err) {
      setError(err);
      setBusy("");
    }
  };

  const pair = async (provider, email, password) => {
    setBusy(provider);
    setError(null);
    try {
      await devicesApi.pair(provider, email, password);
      await load();
    } catch (err) {
      setError(err);
    } finally {
      setBusy("");
    }
  };

  const pairGoogle = async (provider, idToken) => {
    setBusy(provider);
    setError(null);
    try {
      await devicesApi.pairGoogle(provider, idToken);
      await load();
    } catch (err) {
      setError(err);
    } finally {
      setBusy("");
    }
  };

  const pairKey = async (provider, apiKey) => {
    setBusy(provider);
    setError(null);
    try {
      await devicesApi.pairKey(provider, apiKey);
      await load();
    } catch (err) {
      setError(err);
    } finally {
      setBusy("");
    }
  };

  const disconnect = async (provider) => {
    setBusy(provider);
    setError(null);
    try {
      await devicesApi.disconnect(provider);
      await load();
    } catch (err) {
      setError(err);
    } finally {
      setBusy("");
    }
  };

  if (connections === null) return <Spinner />;
  // Only when this build knows of no integration at all. A provider the
  // operator has not configured still appears, switched off: a blank space
  // leaves a member wondering whether the feature exists.
  if (connections.length === 0) return null;

  const activitySource = connections.find((connection) => connection.activitySource)?.provider;
  const nutritionSource = connections.find((connection) => connection.nutritionSource)?.provider;
  const sleepSource = connections.find((connection) => connection.sleepSource)?.provider;
  // Whether there is anything to put in a document: steps, a scale reading, a
  // food diary or a tracked set. The one export button appears only when at
  // least one of them is connected.
  const exportable = connections.some(
    (connection) =>
      connection.connected &&
      (connection.activitySource ||
        connection.bodyCompositionSource ||
        connection.nutritionSource ||
        connection.capabilities?.includes("bar-speed")),
  );

  return (
    <div className="sf-card">
      <div className="sf-row-between">
        <p className="sf-muted" style={{ margin: 0 }}>{t("devices.subtitle")}</p>
        {exportable ? (
          <ExportMenu
            onExport={exportAll}
            busy={exporting}
            size="sf-button-sm"
            formats={["png", "pdf"]}
            label={t("devices.export")}
          />
        ) : null}
      </div>

      {outcome ? (
        <div
          className={outcome === "connected" ? "sf-notice" : "sf-notice sf-notice-warning"}
          style={{ marginTop: "0.6rem" }}
          role="status"
        >
          {outcomeMessage(t, outcome)}{" "}
          <button className="sf-button sf-button-ghost sf-button-sm" onClick={dismiss}>
            {t("common.close")}
          </button>
        </div>
      ) : null}

      <ErrorMessage error={error} />

      {/* The data first - the numbers a member comes back to read. Each
          connected provider contributes what it can; the AI's reading of the
          lot sits at the end, and the controls that pair and unpair the
          accounts below that. */}
      {/* The activity chart once, merged across every connected tracker - the
          day's highest steps and heart rate - rather than one panel per device. */}
      {activitySource ? (
        <DataPanel
          range={range}
          onRange={setRange}
          userId={member}
          onReconnect={readOnly ? null : connect}
          busy={busy}
        />
      ) : null}

      {connections.map((connection) => {
        if (!connection.connected || !connection.bodyCompositionSource) return null;
        return (
          <div key={`data-${connection.provider}`}>
            <BodyCompositionPanel provider={connection.provider} userId={member} />
          </div>
        );
      })}

      {/* Nutrition, just under the activity and body data and before the bar
          speed: the energy and protein the member logged, and their daily
          targets. Rendered once - the panel loads the targets itself even when
          no food app is connected, so a member still sees what to aim for. */}
      <NutritionPanel provider={nutritionSource} range={range} onRange={setRange} userId={member} />

      {/* The week of sleep, after the body and nutrition data and before the
          bar speed: the good/fair/poor read, from the best connected tracker the
          server could read (it falls through the priority order itself). Shown
          whenever any sleep-capable tracker is connected. */}
      {sleepSource ? (
        <SleepPanel userId={member} onReconnect={readOnly ? null : connect} busy={busy} />
      ) : null}

      {/* Bar speed, once and consolidated. Self only: it reads the viewer's own
          last sets, and there is no per-member bar-speed read - the athlete's
          bar speed still rides along in the export and the AI reading. */}
      {!readOnly ? <BarSpeedPanel /> : null}

      {/* The AI's reading of everything above, at the end of the data - one
          reading of the whole picture, not a comment on any single device. */}
      {activitySource ? (
        <HealthFeedbackPanel provider={activitySource} userId={member} canGenerate={canGenerate} />
      ) : null}

      {/* The accounts last: connecting and disconnecting sit under the data
          they produce, not above it. Only on your own page - you manage your
          own accounts, not an athlete's. */}
      {!readOnly ? (
        <>
          <h2 className="sf-subtitle" style={{ marginTop: "1.4rem", marginBottom: 0 }}>
            {t("devices.accounts")}
          </h2>
          {connections.map((connection) => (
        <div key={`account-${connection.provider}`} style={{ marginTop: "0.8rem" }}>
          <div className="sf-row-between">
            <div>
              <strong>{t(`devices.provider.${connection.provider}`)}</strong>
              <div className="sf-muted">
                {!connection.available
                  ? t("devices.unavailable")
                  : connection.connected
                    ? t("devices.connectedSince", { date: (connection.connectedAt || "").slice(0, 10) })
                    : t("devices.notConnected")}
              </div>
            </div>
            {connection.connected ? (
              <button
                className="sf-button sf-button-secondary sf-button-sm"
                onClick={() => disconnect(connection.provider)}
                disabled={busy === connection.provider}
              >
                <FiSlash /> {t("devices.disconnect")}
              </button>
            ) : connection.oauth ? (
              <button
                className="sf-button sf-button-sm"
                onClick={() => connect(connection.provider)}
                disabled={busy === connection.provider || !connection.available}
              >
                <FiLink /> {t("devices.connect")}
              </button>
            ) : null}
          </div>

          {!connection.connected && connection.googleClientId && connection.available ? (
            <GoogleConnectButton
              clientId={connection.googleClientId}
              label={t("devices.connectGoogle")}
              onCredential={(idToken) => pairGoogle(connection.provider, idToken)}
              onError={(err) => setError(err)}
            />
          ) : null}

          {!connection.connected && connection.accountPaired && connection.available ? (
            <AccountPairForm
              provider={connection.provider}
              busy={busy === connection.provider}
              onPair={(email, password) => pair(connection.provider, email, password)}
            />
          ) : null}

          {/* Key-paired providers (Garmin): a single personal API key field. */}
          {!connection.connected && connection.keyPaired && connection.available ? (
            <KeyPairForm
              provider={connection.provider}
              busy={busy === connection.provider}
              onPair={(apiKey) => pairKey(connection.provider, apiKey)}
            />
          ) : null}
        </div>
          ))}
        </>
      ) : null}
    </div>
  );
}

/**
 * What the AI made of the member's health data.
 *
 * Once a day, over ninety days: the window is wide because the question is a
 * direction rather than a day, and the wait is a day because that is how
 * often the numbers underneath move. Asking again an hour later would spend
 * tokens to be told the same thing.
 *
 * Kept until it is replaced. An old reading of a rolling window is out of
 * date rather than a second record, so there is one, and deleting it is how
 * you ask for another.
 */
function HealthFeedbackPanel({ provider, userId, canGenerate = true }) {
  const { t, locale } = useI18n();
  const toastError = useToastError();
  const [feedback, setFeedback] = useState(null);
  const [busy, setBusy] = useState(false);
  // The subscriptions this member may spend, so the button can ask which one
  // pays when there is more than one.
  const [connections, setConnections] = useState([]);
  // The last failed reading, so the troubleshoot console can show the provider,
  // the status and the body - the same way a device read does when its provider
  // cannot be reached.
  const [error, setError] = useState(null);
  // Held until the member confirms: a reading cost money, and the next one
  // cannot be asked for until tomorrow.
  const [removing, setRemoving] = useState(false);

  useEffect(() => {
    // 404 is the ordinary case - nobody has asked yet - so it is not an error
    // to report, it is an empty panel with a button in it.
    devicesApi.healthFeedback(provider, userId).then(setFeedback).catch(() => setFeedback(null));
    aiApi.connections().then(setConnections).catch(() => setConnections([]));
  }, [provider, userId]);

  const generate = async (connectionId) => {
    setBusy(true);
    setError(null);
    try {
      setFeedback(await devicesApi.generateHealthFeedback(provider, connectionId, userId));
    } catch (err) {
      setError(err);
      toastError(err);
    } finally {
      setBusy(false);
    }
  };

  const remove = async () => {
    setBusy(true);
    try {
      await devicesApi.deleteHealthFeedback(provider);
      setFeedback(null);
    } catch (err) {
      toastError(err);
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="sf-ai-feedback" style={{ marginTop: "0.8rem" }}>
      <div className="sf-row-between">
        <strong>
          <FiCpu /> {t("devices.aiFeedback")}
        </strong>
        {/* The controls only for someone who may spend a subscription on this
            reading - the member, or a coach or nutritionist reviewing them. A
            public visitor reads the reading, they do not generate or delete it. */}
        {canGenerate ? (
          <div className="sf-row" style={{ gap: "0.3rem" }}>
            {/* Asked for as often as the member likes, through whichever
                subscription they pick: the reading replaces the one before it,
                since the ninety days it describes have moved on. */}
            <AskButton
              connections={connections}
              onAsk={generate}
              busy={busy}
              label={feedback ? t("devices.aiFeedbackAgain") : t("devices.aiFeedbackAsk")}
              tooltip={t("devices.aiFeedbackHelp")}
            />
            {feedback && !userId ? (
              <button
                type="button"
                className="sf-button-ghost sf-button-sm"
                onClick={() => setRemoving(true)}
                disabled={busy}
                aria-label={t("ai.deleteFeedback")}
                title={t("ai.deleteFeedback")}
              >
                <FiTrash2 />
              </button>
            ) : null}
          </div>
        ) : null}
      </div>

      {/* When the provider failed, the status and body under a copy button, so
          the member can share the troubleshoot - the same console a device read
          shows. */}
      <DebugConsole error={error} />

      {feedback ? (
        <>
          <div className="sf-bubble-markdown">
            <ReactMarkdown>{feedback.content}</ReactMarkdown>
          </div>
          <p className="sf-ai-credit">
            {t("ai.generatedBy", {
              connection: feedback.connection || feedback.model || feedback.provider || "",
              date: longDate(locale, feedback.updatedAt),
            })}
            {feedback.days ? ` · ${t("devices.aiFeedbackWindow", { days: feedback.days })}` : ""}
          </p>
        </>
      ) : (
        <p className="sf-muted" style={{ margin: 0 }}>{t("devices.aiFeedbackEmpty")}</p>
      )}

      {removing ? (
        <ConfirmModal
          title={t("ai.deleteFeedback")}
          message={t("ai.deleteFeedbackConfirm")}
          confirmLabel={t("common.delete")}
          busy={busy}
          onClose={() => setRemoving(false)}
          onConfirm={() => {
            setRemoving(false);
            remove();
          }}
        />
      ) : null}
    </div>
  );
}

/**
 * One provider's step counts, in whichever window the member picks.
 *
 * Each range is a fresh read rather than one big fetch sliced locally: the
 * provider caps a request at ninety days, which is exactly the widest window
 * offered, so there is nothing to be gained by asking for more than what is
 * being looked at.
 */
// reconnectProviders is the distinct list of providers an aggregated read
// flagged as needing a reconnect (a stale grant, or a scope the member linked
// before the app asked for it), gathered across however many issue lists the
// panel has - steps and heart rate share a panel, so both are passed in.
function reconnectProviders(...issueLists) {
  const seen = new Set();
  const out = [];
  for (const list of issueLists) {
    for (const issue of list || []) {
      if (issue?.reconnect && !seen.has(issue.provider)) {
        seen.add(issue.provider);
        out.push(issue.provider);
      }
    }
  }
  return out;
}

// A connected provider whose grant went stale (a permission added after it was
// linked - sleep on a watch connected before sleep existed is the usual case)
// fails its read with a reconnect flag. Rather than only logging it, offer the
// member the one action that fixes it. Null onReconnect (viewing another
// member's data, where the viewer cannot reconnect their account) hides it.
function ReconnectNotice({ providers, onReconnect, busy }) {
  const { t } = useI18n();
  if (!onReconnect || !providers.length) return null;
  return (
    <div className="sf-notice sf-notice-warning" style={{ marginTop: "0.7rem" }}>
      {providers.map((provider) => (
        <div
          key={provider}
          className="sf-row"
          style={{ justifyContent: "space-between", alignItems: "center", gap: "0.6rem", flexWrap: "wrap" }}
        >
          <span>{t("devices.reconnectHint", { provider: t(`devices.provider.${provider}`) })}</span>
          <button
            className="sf-button sf-button-sm"
            onClick={() => onReconnect(provider)}
            disabled={busy === provider}
          >
            <FiLink /> {t("devices.reconnect")}
          </button>
        </div>
      ))}
    </div>
  );
}

function DataPanel({ range, onRange, userId, onReconnect, busy }) {
  const { t } = useI18n();
  const [series, setSeries] = useState(null);
  const [heart, setHeart] = useState(null);
  const [heartError, setHeartError] = useState(null);
  const [error, setError] = useState(null);
  const [loading, setLoading] = useState(false);

  const load = useCallback(async () => {
    setLoading(true);
    setError(null);
    // Merged across every connected tracker, the day's highest reading. Steps
    // and heart rate are fetched apart: a provider reaches back ninety days for
    // steps but only a fortnight for heart rate, so one is expected to be
    // shorter on the wider views, and a failed call must never blank the other.
    // Failures are quiet - the backend graphs what it could and names the
    // providers it could not read in `issues`, which go to the debug console.
    try {
      const stepSeries = await devicesApi.stepsAll(range, userId);
      setSeries(stepSeries);
      (stepSeries?.issues || []).forEach((issue) =>
        console.error(`[steps:${issue.provider}]`, issue.error));
    } catch (err) {
      setError(err);
      setSeries(null);
      console.error("[steps]", err);
    }
    try {
      const heartSeries = await devicesApi.heartRateAll(range, userId);
      setHeart(heartSeries);
      setHeartError(null);
      (heartSeries?.issues || []).forEach((issue) =>
        console.error(`[heart-rate:${issue.provider}]`, issue.error));
    } catch (err) {
      setHeart(null);
      setHeartError(err);
      console.error("[heart-rate]", err);
    } finally {
      setLoading(false);
    }
  }, [range, userId]);

  useEffect(() => {
    load();
  }, [load]);

  const peak = Math.max(1, ...(series?.days || []).map((day) => day.steps));

  // The most recent day the watch actually recorded - "last" rather than
  // "today", because today's reading only exists once it has been synced.
  const latest = [...(heart?.days || [])].reverse().find((day) => day.known) || null;

  // Providers connected but out of date for activity - the merge left them out,
  // and reconnecting is the fix. Steps and heart rate both feed this panel.
  const reconnects = reconnectProviders(series?.issues, heart?.issues);

  return (
    <div style={{ marginTop: "0.8rem" }}>
      <div className="sf-row" style={{ gap: "0.3rem", flexWrap: "wrap" }}>
        {RANGES.map((name) => (
          <button
            key={name}
            className={`sf-button sf-button-sm ${range === name ? "" : "sf-button-secondary"}`}
            onClick={() => onRange(name)}
          >
            {t(`devices.range.${name}`)}
          </button>
        ))}
        <button
          className="sf-button sf-button-ghost sf-button-sm"
          onClick={load}
          disabled={loading}
          aria-label={t("common.refresh")}
          title={t("common.refresh")}
        >
          <FiRefreshCw />
        </button>
      </div>

      <ErrorMessage error={error} />

      <ReconnectNotice providers={reconnects} onReconnect={onReconnect} busy={busy} />

      {loading && !series ? <Spinner /> : null}

      {series ? (
        <>
          <div className="sf-row" style={{ gap: "1.4rem", marginTop: "0.7rem", flexWrap: "wrap" }}>
            <div>
              <div className="sf-muted">{t("devices.total")}</div>
              {/* Coloured only over a single day, where the total is itself a
                  day's count. */}
              <strong
                className={`sf-steps-figure ${series.days.length === 1 ? stepTone(series.total) : ""}`.trim()}
              >
                {series.total.toLocaleString()}
              </strong>
            </div>
            {AVERAGED.has(series.range) ? (
              <div>
                <div className="sf-muted">{t("devices.dailyAverage")}</div>
                <strong className={`sf-steps-figure ${stepTone(series.dailyAverage)}`}>
                  {series.dailyAverage.toLocaleString()}
                </strong>
              </div>
            ) : null}
            {latest ? (
              <div>
                <div className="sf-muted">{t("devices.latestBpm")}</div>
                <strong className={`sf-steps-figure sf-zone-${latest.zone}`}>
                  {latest.avg}
                  <span className="sf-muted" style={{ fontSize: "0.8rem" }}> {t("devices.bpm")}</span>
                </strong>
              </div>
            ) : null}
          </div>

          {/* A bar per day, drawn with a div rather than a chart library: one
              series of plain numbers does not justify a dependency. */}
          <div className="sf-steps-chart" aria-hidden="true">
            {series.days.map((day) => (
              <div
                key={day.date}
                className={`sf-steps-bar ${stepTone(day.steps)}`}
                style={{ height: `${Math.round((day.steps / peak) * 100)}%` }}
                title={`${day.date}: ${day.steps.toLocaleString()}`}
              />
            ))}
          </div>

          {heart && !heart.clamped ? <HeartSection heart={heart} t={t} /> : null}
          {heart?.clamped ? (
            <p className="sf-muted" style={{ marginTop: "0.8rem" }}>
              {t("devices.heartRangeTooWide")}
            </p>
          ) : null}
          {!heart && heartError ? (
            <p className="sf-muted" style={{ marginTop: "0.8rem" }}>{t("devices.noHeartRate")}</p>
          ) : null}

          {/* The same numbers, readable: the bars are decoration, and a member
              using a screen reader is owed the counts themselves. */}
          <details style={{ marginTop: "0.5rem" }}>
            <summary className="sf-muted">{t("devices.perDay")}</summary>
            <div className="sf-table-wrapper">
              <table className="sf-table">
                <tbody>
                  {series.days.map((day) => (
                    <tr key={day.date}>
                      <td>{day.date}</td>
                      <td className={`sf-table-num sf-steps-figure ${stepTone(day.steps)}`}>
                        {day.steps.toLocaleString()}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </details>
        </>
      ) : null}
    </div>
  );
}

/**
 * Heart rate over the same days, each one coloured by the hardest zone it
 * reached.
 *
 * The zones are the provider's own four bands, not thresholds worked out here
 * from a birthday: a zone depends on somebody's maximum heart rate, and
 * guessing it would put a confident colour on a number that had not earned it.
 */
function HeartSection({ heart, t }) {
  const days = heart.days.filter((day) => day.known);
  if (days.length === 0) {
    return <p className="sf-muted" style={{ marginTop: "0.8rem" }}>{t("devices.noHeartRate")}</p>;
  }

  const peak = Math.max(1, ...days.map((day) => day.max || day.avg));

  return (
    <div style={{ marginTop: "1.1rem" }}>
      <div className="sf-row" style={{ gap: "1.4rem", flexWrap: "wrap" }}>
        <div>
          <div className="sf-muted">{t("devices.averageBpm")}</div>
          <strong className="sf-steps-figure">{heart.averageBpm}</strong>
        </div>
        <div>
          <div className="sf-muted">{t("devices.peakBpm")}</div>
          <strong className="sf-steps-figure">{heart.peakBpm}</strong>
        </div>
      </div>

      <div className="sf-steps-chart" aria-hidden="true">
        {heart.days.map((day) => (
          <div
            key={day.date}
            className={`sf-steps-bar sf-zone-${day.known ? day.zone : "none"}`}
            style={{ height: `${Math.round(((day.max || day.avg) / peak) * 100)}%` }}
            title={`${day.date}: ${day.avg} bpm (${t(`devices.zone.${day.zone}`)})`}
          />
        ))}
      </div>

      {/* What the colours mean, since four bands of colour explain nothing on
          their own. */}
      <div className="sf-row" style={{ gap: "0.9rem", flexWrap: "wrap", marginTop: "0.4rem" }}>
        {["light", "moderate", "vigorous", "peak"].map((zone) => (
          <span key={zone} className="sf-muted sf-zone-key">
            <i className={`sf-zone-dot sf-zone-${zone}`} /> {t(`devices.zone.${zone}`)}
          </span>
        ))}
      </div>
    </div>
  );
}

/**
 * The latest reading of every measure the member's scale takes.
 *
 * No chart and no range: this is "where am I now". Each measure carries its
 * own date, because a scale does not take every measure every time - fat is
 * only read barefoot - and a value from last month should say so.
 */
function BodyCompositionPanel({ provider, userId }) {
  const { t } = useI18n();
  const reauthToast = useReauthToast();
  const [data, setData] = useState(null);
  const [error, setError] = useState(null);
  const [loading, setLoading] = useState(false);

  const load = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      setData(await devicesApi.bodyComposition(provider, userId));
    } catch (err) {
      setError(err);
      setData(null);
      // An expired provider grant is not a lost session: surface it as a
      // "reconnect this partner" toast, never a sign-out.
      if (isReauthorizeError(err)) reauthToast(provider);
    } finally {
      setLoading(false);
    }
  }, [provider, userId, reauthToast]);

  useEffect(() => {
    load();
  }, [load]);

  return (
    <div style={{ marginTop: "1rem" }}>
      <div className="sf-row" style={{ gap: "0.3rem" }}>
        <strong>{t("devices.bodyComposition.title")}</strong>
        <button
          className="sf-button sf-button-ghost sf-button-sm"
          onClick={load}
          disabled={loading}
          aria-label={t("common.refresh")}
          title={t("common.refresh")}
        >
          <FiRefreshCw />
        </button>
      </div>

      <ErrorMessage error={error} />
      {loading && !data ? <Spinner /> : null}

      {data && data.measures.length === 0 ? (
        <p className="sf-muted">{t("devices.bodyComposition.empty")}</p>
      ) : null}

      {data && data.measures.length > 0 ? (
        <div className="sf-body-grid">
          {data.measures.map((measure) => (
            <div key={measure.type} className="sf-body-tile">
              <div className="sf-muted">{t(`devices.bodyComposition.measure.${measure.type}`)}</div>
              <strong className="sf-steps-figure">
                {measure.value.toLocaleString(undefined, { maximumFractionDigits: 1 })}
                {measure.unit ? (
                  <span className="sf-muted" style={{ fontSize: "0.8rem" }}>
                    {" "}
                    {measure.unit === "kg/m2" ? "kg/m²" : measure.unit}
                  </span>
                ) : null}
              </strong>
              <div className="sf-muted" style={{ fontSize: "0.75rem" }}>
                {t("devices.bodyComposition.takenOn", { date: (measure.takenAt || "").slice(0, 10) })}
              </div>
            </div>
          ))}
        </div>
      ) : null}
    </div>
  );
}

/** Protein bar tone: amber under the minimum of the band, green at or above it. */
function proteinTone(grams, min) {
  if (!min) return "sf-nut-neutral";
  return grams >= min ? "sf-nut-ok" : "sf-nut-under";
}

/** Energy bar tone against maintenance: a deficit, maintenance, or a surplus. */
function kcalTone(kcal, maintenance) {
  if (!maintenance) return "sf-nut-neutral";
  if (kcal < maintenance * 0.92) return "sf-nut-deficit";
  if (kcal > maintenance * 1.08) return "sf-nut-surplus";
  return "sf-nut-ok";
}

/**
 * Logged nutrition and the member's daily targets.
 *
 * Two histograms - protein a day and energy a day - when a food app is
 * connected, each bar coloured by where it fell against the target. Then the
 * targets themselves: the ideal protein band and the maintenance energy,
 * computed from the member's body and shown even when nothing is logged, so
 * there is always something to aim for. A missing height is a prompt, not a
 * blank: the one field that unlocks the rest.
 */
// --- sleep ---

/** Minutes as "7h12". */
function formatSleepHM(minutes) {
  return `${Math.floor(minutes / 60)}h${String(minutes % 60).padStart(2, "0")}`;
}

/** The weekday a night's morning falls on, in the browser's locale ("Mon"). */
function sleepWeekday(date) {
  const [y, m, d] = String(date).split("-").map(Number);
  if (!y || !m || !d) return date;
  return new Date(y, m - 1, d).toLocaleDateString(undefined, { weekday: "short" });
}

// Traffic-light inks for the week: green a good night, amber a fair one, red a
// short one - the three values the chart shows.
const SLEEP_STATUS_INK = { good: "#22c55e", fair: "#f59e0b", poor: "#ef4444" };
// Three bar heights, so the week reads good/fair/poor at a glance rather than as
// raw hours.
const SLEEP_STATUS_RANK = { good: 3, fair: 2, poor: 1 };

/**
 * The last seven nights, from the best connected tracker the server could read -
 * it tries them in priority order (a watch's night before a scale's, Garmin
 * last) and shows the first with data: a bar a night read good/fair/poor - green,
 * amber or red - with the hours slept on hover. A night with nothing recorded is
 * an empty slot, so the week always shows seven days. A source that errored or
 * had nothing (a tracker that needs reconnecting, say) does not blank the panel:
 * it is logged in the troubleshoot console, and the next source is shown.
 */
function SleepPanel({ userId, onReconnect, busy }) {
  const { t } = useI18n();
  const [data, setData] = useState(null);
  const [error, setError] = useState(null);
  const [loading, setLoading] = useState(false);

  const load = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      const week = await devicesApi.sleepAll(userId);
      // Provider errors the server graphed around - a tracker that needs
      // reconnecting, an outage - logged for troubleshooting while the chart
      // still shows whatever source had nights.
      (week?.issues || []).forEach((issue) =>
        console.error(`[sleep:${issue.provider}]`, issue.error));
      if (week?.error) console.error(`[sleep:${week.provider || "?"}]`, week.error);
      setData(week);
    } catch (err) {
      console.error("[sleep]", err);
      setError(err);
      setData(null);
    } finally {
      setLoading(false);
    }
  }, [userId]);

  useEffect(() => {
    load();
  }, [load]);

  const days = (data && data.days) || [];
  const recorded = days.some((day) => day.asleepMin > 0);
  // Sleep sources connected but out of date - the one the member actually asked
  // about (Fitbit, via Google Health) often lives here while Garmin carries the
  // chart, so this is where the reconnect prompt earns its place.
  const reconnects = reconnectProviders(data?.issues);

  return (
    <div style={{ marginTop: "1rem" }}>
      <div className="sf-row" style={{ gap: "0.4rem", alignItems: "center" }}>
        <strong>{t("devices.sleep.title")}</strong>
        <span className="sf-muted" style={{ fontSize: "0.8rem" }}>{t("devices.sleep.subtitle")}</span>
        <button
          className="sf-button sf-button-ghost sf-button-sm"
          onClick={load}
          disabled={loading}
          aria-label={t("common.refresh")}
          title={t("common.refresh")}
        >
          <FiRefreshCw />
        </button>
      </div>

      <ErrorMessage error={error} />
      <ReconnectNotice providers={reconnects} onReconnect={onReconnect} busy={busy} />
      {loading && !data ? <Spinner /> : null}
      {data && !recorded ? <p className="sf-muted">{t("devices.sleep.empty")}</p> : null}

      {recorded ? (
        <>
          <div className="sf-muted" style={{ fontSize: "0.85rem", marginTop: "0.2rem" }}>
            {barSpeedSource(t, data.provider)}
          </div>

          <div
            aria-hidden="true"
            style={{ display: "flex", alignItems: "flex-end", gap: "4px", height: "72px", marginTop: "0.5rem" }}
          >
            {days.map((day, index) => {
              const ink = SLEEP_STATUS_INK[day.status] || "transparent";
              const rank = SLEEP_STATUS_RANK[day.status] || 0;
              return (
                <div
                  key={index}
                  style={{ flex: 1, display: "flex", flexDirection: "column", alignItems: "center", height: "100%", justifyContent: "flex-end" }}
                  title={day.asleepMin > 0 ? `${day.date} · ${formatSleepHM(day.asleepMin)} (${t(`devices.sleep.status.${day.status}`)})` : day.date}
                >
                  <div
                    style={{
                      width: "100%",
                      height: `${(rank / 3) * 100}%`,
                      background: ink,
                      borderRadius: "2px 2px 0 0",
                      minHeight: rank > 0 ? "3px" : 0,
                    }}
                  />
                  <span className="sf-muted" style={{ fontSize: "0.6rem", marginTop: "2px" }}>
                    {sleepWeekday(day.date)}
                  </span>
                </div>
              );
            })}
          </div>

          <div className="sf-row" style={{ gap: "1rem", marginTop: "0.3rem", flexWrap: "wrap" }}>
            {["good", "fair", "poor"].map((status) => (
              <span
                key={status}
                className="sf-muted"
                style={{ display: "inline-flex", alignItems: "center", gap: "0.3rem", fontSize: "0.8rem" }}
              >
                <i style={{ background: SLEEP_STATUS_INK[status], width: 10, height: 10, display: "inline-block", borderRadius: 2 }} />
                {t(`devices.sleep.status.${status}`)}
              </span>
            ))}
          </div>
        </>
      ) : null}
    </div>
  );
}

function NutritionPanel({ provider, range, onRange, userId }) {
  const { t } = useI18n();
  const reauthToast = useReauthToast();
  const [series, setSeries] = useState(null);
  const [targets, setTargets] = useState(null);
  const [error, setError] = useState(null);
  const [loading, setLoading] = useState(false);

  const load = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      if (provider) {
        // The nutrition read carries the targets with it, so one call answers
        // both "what did I eat" and "what should I aim for".
        const data = await devicesApi.nutrition(provider, range, userId);
        setSeries(data);
        setTargets(data.targets || null);
      } else {
        // No food app: the targets still stand on their own.
        setSeries(null);
        setTargets(await devicesApi.nutritionTargets(userId));
      }
    } catch (err) {
      setError(err);
      // Reconnect-the-partner toast, never a sign-out.
      if (isReauthorizeError(err)) reauthToast(provider);
    } finally {
      setLoading(false);
    }
  }, [provider, range, userId, reauthToast]);

  useEffect(() => {
    load();
  }, [load]);

  const days = series?.days || [];
  const hasSeries = days.length > 0;
  const proteinPeak = Math.max(1, ...days.map((day) => day.proteinG));
  const kcalPeak = Math.max(1, ...days.map((day) => day.kcal));
  const hasTargets =
    targets && (targets.proteinMaxG > 0 || targets.maintenanceKcal > 0 || targets.needsHeight);

  // Nothing to show at all - no food logged, and no target computable.
  if (!loading && !hasSeries && !hasTargets && !error) return null;

  return (
    <div style={{ marginTop: "1rem" }}>
      <div className="sf-row" style={{ gap: "0.3rem" }}>
        <strong>{t("devices.nutrition.title")}</strong>
        <button
          className="sf-button sf-button-ghost sf-button-sm"
          onClick={load}
          disabled={loading}
          aria-label={t("common.refresh")}
          title={t("common.refresh")}
        >
          <FiRefreshCw />
        </button>
      </div>

      <ErrorMessage error={error} />
      {loading && !hasSeries && !hasTargets ? <Spinner /> : null}

      {provider && hasSeries ? (
        <div className="sf-row" style={{ gap: "0.3rem", flexWrap: "wrap", marginTop: "0.5rem" }}>
          {RANGES.map((name) => (
            <button
              key={name}
              className={`sf-button sf-button-sm ${range === name ? "" : "sf-button-secondary"}`}
              onClick={() => onRange(name)}
            >
              {t(`devices.range.${name}`)}
            </button>
          ))}
        </div>
      ) : null}

      {hasSeries ? (
        <>
          <div className="sf-row" style={{ gap: "1.4rem", marginTop: "0.7rem", flexWrap: "wrap" }}>
            <div>
              <div className="sf-muted">{t("devices.nutrition.avgProtein")}</div>
              <strong className="sf-steps-figure">
                {Math.round(series.avgProteinG).toLocaleString()}
                <span className="sf-muted" style={{ fontSize: "0.8rem" }}>
                  {" "}
                  {t("devices.nutrition.gramsUnit")}
                </span>
              </strong>
            </div>
            <div>
              <div className="sf-muted">{t("devices.nutrition.avgKcal")}</div>
              <strong className="sf-steps-figure">
                {Math.round(series.avgKcal).toLocaleString()}
                <span className="sf-muted" style={{ fontSize: "0.8rem" }}>
                  {" "}
                  {t("devices.nutrition.kcalUnit")}
                </span>
              </strong>
            </div>
            <div>
              <div className="sf-muted">{t("devices.nutrition.loggedDays")}</div>
              <strong className="sf-steps-figure">{series.loggedDays}</strong>
            </div>
          </div>

          <div className="sf-muted" style={{ marginTop: "0.8rem", fontSize: "0.8rem" }}>
            {t("devices.nutrition.proteinChart")}
          </div>
          <div className="sf-steps-chart" aria-hidden="true">
            {days.map((day) => (
              <div
                key={day.date}
                className={`sf-steps-bar ${proteinTone(day.proteinG, targets?.proteinMinG)}`}
                style={{ height: `${Math.round((day.proteinG / proteinPeak) * 100)}%` }}
                title={`${day.date}: ${Math.round(day.proteinG)} ${t("devices.nutrition.gramsUnit")}`}
              />
            ))}
          </div>

          <div className="sf-muted" style={{ marginTop: "0.8rem", fontSize: "0.8rem" }}>
            {t("devices.nutrition.kcalChart")}
          </div>
          <div className="sf-steps-chart" aria-hidden="true">
            {days.map((day) => (
              <div
                key={day.date}
                className={`sf-steps-bar ${kcalTone(day.kcal, targets?.maintenanceKcal)}`}
                style={{ height: `${Math.round((day.kcal / kcalPeak) * 100)}%` }}
                title={`${day.date}: ${Math.round(day.kcal).toLocaleString()} ${t("devices.nutrition.kcalUnit")}`}
              />
            ))}
          </div>

          <details style={{ marginTop: "0.5rem" }}>
            <summary className="sf-muted">{t("devices.perDay")}</summary>
            <div className="sf-table-wrapper">
              <table className="sf-table">
                <tbody>
                  {days.map((day) => (
                    <tr key={day.date}>
                      <td>{day.date}</td>
                      <td className="sf-table-num">
                        {Math.round(day.proteinG)} {t("devices.nutrition.gramsUnit")}
                      </td>
                      <td className="sf-table-num">
                        {Math.round(day.kcal).toLocaleString()} {t("devices.nutrition.kcalUnit")}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </details>
        </>
      ) : null}

      {hasTargets ? <NutritionTargets targets={targets} t={t} /> : null}
    </div>
  );
}

/**
 * The ideal protein band and maintenance energy, or - when the height is the
 * one thing missing - a prompt to fill it in. Estimated figures carry a plain
 * warning that they are approximate.
 */
function NutritionTargets({ targets, t }) {
  if (targets.needsHeight) {
    return <p className="sf-muted" style={{ marginTop: "0.8rem" }}>{t("devices.nutrition.needHeight")}</p>;
  }
  return (
    <div style={{ marginTop: "0.9rem" }}>
      <strong>{t("devices.nutrition.targetsTitle")}</strong>
      <div className="sf-body-grid" style={{ marginTop: "0.5rem" }}>
        {targets.proteinMaxG > 0 ? (
          <div className="sf-body-tile">
            <div className="sf-muted">{t("devices.nutrition.idealProtein")}</div>
            {/* The rule first - "1.6-2.2 g x 64 kg FFM" from the constants -
                then the kilograms it works out to. */}
            {targets.proteinPerKgMax > 0 && targets.fatFreeMassKg > 0 ? (
              <div className="sf-muted" style={{ fontSize: "0.75rem" }}>
                {t("devices.nutrition.proteinRule", {
                  min: targets.proteinPerKgMin,
                  max: targets.proteinPerKgMax,
                  ffm: Math.round(targets.fatFreeMassKg),
                })}
              </div>
            ) : null}
            <strong className="sf-steps-figure">
              {Math.round(targets.proteinMinG)}–{Math.round(targets.proteinMaxG)}
              <span className="sf-muted" style={{ fontSize: "0.8rem" }}>
                {" "}
                {t("devices.nutrition.gramsUnit")}
              </span>
            </strong>
          </div>
        ) : null}
        {targets.maintenanceKcal > 0 ? (
          <div className="sf-body-tile">
            <div className="sf-muted">{t("devices.nutrition.maintenance")}</div>
            <strong className="sf-steps-figure">
              {Math.round(targets.maintenanceKcal).toLocaleString()}
              <span className="sf-muted" style={{ fontSize: "0.8rem" }}>
                {" "}
                {t("devices.nutrition.kcalUnit")}
              </span>
            </strong>
          </div>
        ) : null}
      </div>
      {targets.estimated ? (
        <p className="sf-muted" style={{ marginTop: "0.5rem", fontSize: "0.8rem" }}>
          {t("devices.nutrition.estimate")}
        </p>
      ) : null}
    </div>
  );
}

/**
 * Signing in to an account-paired provider (Stance): an email and a password,
 * exchanged once for a grant. The password is never stored - only the tokens
 * the API gets back are - so the field is write-only and the form clears on
 * success.
 */
/* Google Identity Services, loaded once and shared. */
let gsiScriptPromise = null;
function loadGsi() {
  if (gsiScriptPromise) return gsiScriptPromise;
  gsiScriptPromise = new Promise<void>((resolve, reject) => {
    if ((window as any).google?.accounts?.id) {
      resolve();
      return;
    }
    const script = document.createElement("script");
    script.src = "https://accounts.google.com/gsi/client";
    script.async = true;
    script.onload = () => resolve();
    script.onerror = () => reject(new Error("Could not load Google sign-in"));
    document.head.appendChild(script);
  });
  return gsiScriptPromise;
}

/**
 * "Sign in with Google", rendered by Google's own library. It hands back a
 * Google ID token (the credential), which the caller sends to the API to be
 * exchanged for a session - the same ID-token sign-in the mobile app does. No
 * secret is involved: the client id is public.
 */
function GoogleConnectButton({ clientId, label, onCredential, onError }) {
  const holder = useRef(null);
  useEffect(() => {
    let cancelled = false;
    loadGsi()
      .then(() => {
        if (cancelled || !(window as any).google?.accounts?.id || !holder.current) return;
        (window as any).google.accounts.id.initialize({
          client_id: clientId,
          callback: (response) => {
            if (response?.credential) onCredential(response.credential);
          },
        });
        holder.current.innerHTML = "";
        (window as any).google.accounts.id.renderButton(holder.current, {
          type: "standard",
          theme: "outline",
          size: "medium",
          text: "continue_with",
        });
      })
      .catch((err) => onError && onError(err));
    return () => {
      cancelled = true;
    };
  }, [clientId, onCredential, onError]);

  return (
    <div style={{ marginTop: "0.5rem" }}>
      <div ref={holder} aria-label={label} />
    </div>
  );
}

function KeyPairForm({ provider, busy, onPair }) {
  const { t } = useI18n();
  const [key, setKey] = useState("");

  const submit = (event) => {
    event.preventDefault();
    if (!key.trim()) return;
    onPair(key.trim());
  };

  return (
    <form className="sf-row" style={{ gap: "0.5rem", marginTop: "0.6rem", flexWrap: "wrap" }} onSubmit={submit}>
      <input
        className="sf-input"
        type="password"
        autoComplete="off"
        placeholder={t(`devices.pairKey.${provider}.label`)}
        value={key}
        onChange={(event) => setKey(event.target.value)}
        style={{ flex: 1, minWidth: 240 }}
      />
      <button className="sf-button sf-button-sm" type="submit" disabled={busy || !key.trim()}>
        <FiLink /> {t("devices.connect")}
      </button>
      <p className="sf-muted" style={{ flexBasis: "100%", margin: "0.2rem 0 0" }}>
        {t(`devices.pairKey.${provider}.hint`)}
      </p>
    </form>
  );
}

function AccountPairForm({ provider, busy, onPair }) {
  const { t } = useI18n();
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");

  const submit = (event) => {
    event.preventDefault();
    if (!email.trim() || !password) return;
    onPair(email.trim(), password);
  };

  return (
    <form className="sf-row" style={{ gap: "0.5rem", marginTop: "0.6rem", flexWrap: "wrap" }} onSubmit={submit}>
      <input
        className="sf-input"
        type="email"
        autoComplete="off"
        placeholder={t(`devices.pair.${provider}.email`)}
        value={email}
        onChange={(event) => setEmail(event.target.value)}
        style={{ flex: 1, minWidth: 180 }}
      />
      <input
        className="sf-input"
        type="password"
        autoComplete="off"
        placeholder={t("devices.pair.password")}
        value={password}
        onChange={(event) => setPassword(event.target.value)}
        style={{ flex: 1, minWidth: 160 }}
      />
      <button className="sf-button sf-button-sm" type="submit" disabled={busy || !email.trim() || !password}>
        <FiLink /> {t("devices.connect")}
      </button>
    </form>
  );
}

/**
 * The most recent set of each lift, consolidated across sources.
 *
 * One small chart a lift: a column a rep, the filled bar its mean concentric
 * speed and the tick above it the rep's peak, the gap between them the rep.
 * Under each, the load and the two RPEs: what the member rated the set, and
 * what the bar speed said it really was. The set shown is the latest of that
 * lift whichever produced it - a set StrongFish captured itself, or one read
 * off a connected tracker - each labelled with where it came from.
 *
 * Rendered once, not per device, and silent when there is nothing to show: a
 * member who tracks no bar speed sees no empty panel.
 */
function BarSpeedPanel() {
  const { t } = useI18n();
  const { user } = useAuth();
  const [sets, setSets] = useState(null);
  const [error, setError] = useState(null);

  useEffect(() => {
    devicesApi.barSpeedList().then(setSets).catch(setError);
  }, []);

  if (error) {
    return (
      <div style={{ marginTop: "0.8rem" }}>
        <p className="sf-muted">{tErrorText(t, error)}</p>
        <DebugConsole error={error} />
      </div>
    );
  }
  if (!sets || sets.length === 0) return null;

  return (
    <div style={{ marginTop: "0.8rem" }}>
      <strong>{t("devices.barSpeed.title")}</strong>

      {/* What the two series are, since a filled bar and a tick explain nothing
          on their own. */}
      <div className="sf-row" style={{ gap: "0.9rem", flexWrap: "wrap", marginTop: "0.3rem" }}>
        <span className="sf-muted sf-vel-key">
          <i className="sf-vel-swatch sf-vel-swatch-mean" /> {t("devices.barSpeed.legendMean")}
        </span>
        <span className="sf-muted sf-vel-key">
          <i className="sf-vel-swatch sf-vel-swatch-peak" /> {t("devices.barSpeed.legendPeak")}
        </span>
      </div>

      {sets.map((set) => (
        <BarSpeedSet key={set.lift} set={set} t={t} metric={user?.effortMetric} />
      ))}
    </div>
  );
}

/** How much the bar slowed across the set, as a percentage of the fastest rep. */
function velocityLoss(velocities) {
  if (!velocities || velocities.length < 2) return 0;
  const best = Math.max(...velocities);
  const last = velocities[velocities.length - 1];
  if (best <= 0 || last >= best) return 0;
  return Math.round(((best - last) / best) * 100);
}

/**
 * One lift's last set: its heading, a column per rep showing mean (bar) and
 * peak (tick), the set's mean and peak speed and how much it slowed, and the
 * per-rep numbers in full underneath.
 */
const LIFT_KEYS = new Set(["squat", "bench", "deadlift"]);

function BarSpeedSet({ set, t, metric }) {
  const means = set.repVelocities || [];
  const peaks = set.repPeakVelocities || [];
  // Mean and peak share one scale, so the gap between the bar and its tick is
  // read the same from one rep to the next.
  const ceiling = Math.max(0.01, ...means, ...peaks);
  const loss = velocityLoss(means);
  // One colour per lift - squat yellow, bench red, deadlift green - so the
  // three charts read apart, the same inks the export uses.
  const liftInk = LIFT_KEYS.has(set.lift) ? `var(--sf-lift-${set.lift})` : "var(--sf-primary)";
  // The tracker's measured effort, in the member's chosen scale - RPE, or the
  // reps-in-reserve it implies.
  const rir = isRir(metric);
  const rpe =
    set.givenRpe && set.predictedRpe
      ? t(`devices.barSpeed.${rir ? "rirPair" : "rpePair"}`, {
          given: formatEffort(set.givenRpe, metric),
          real: formatEffort(set.predictedRpe, metric),
        })
      : set.predictedRpe
        ? t(`devices.barSpeed.${rir ? "rirReal" : "rpeReal"}`, { real: formatEffort(set.predictedRpe, metric) })
        : "";
  // The velocity-based estimate, read per lift off the last rep - shown beside
  // the measured one, and available with no rated history.
  const estimate = estimateEffort(set.lift, lastRepVelocity(means));
  const est = estimate
    ? t(`devices.barSpeed.${rir ? "estRir" : "estRpe"}`, { value: formatEffort(estimate.rpe, metric) })
    : "";

  return (
    <div style={{ marginTop: "0.9rem" }}>
      <div className="sf-muted" style={{ fontSize: "0.85rem" }}>
        <strong style={{ color: liftInk }}>{t(`devices.lift.${set.lift}`)}</strong>
        {set.weightKg ? ` · ${t("devices.barSpeed.load", { weight: fmt(set.weightKg), reps: set.reps })}` : ""}
        {rpe ? ` · ${rpe}` : ""}
        {est ? ` · ${est}` : ""}
        {set.source ? (
          <span style={{ marginLeft: "0.4rem", fontSize: "0.72rem", opacity: 0.75 }}>
            · {barSpeedSource(t, set.source)}
          </span>
        ) : null}
        <span className="sf-badge" style={{ marginLeft: "0.4rem" }}>
          {t(`devices.barSpeed.setType_${set.setType || "warmup"}`)}
        </span>
        {set.tempoVariation ? (
          <span className="sf-badge" style={{ marginLeft: "0.3rem" }}>{t("devices.barSpeed.tempoVariation")}</span>
        ) : null}
      </div>

      <div className="sf-row" style={{ gap: "1.4rem", marginTop: "0.4rem", flexWrap: "wrap" }}>
        {set.meanVelocity ? (
          <div>
            <div className="sf-muted">{t("devices.barSpeed.mean")}</div>
            <strong className="sf-steps-figure">{set.meanVelocity.toFixed(2)}<span className="sf-muted" style={{ fontSize: "0.8rem" }}> m/s</span></strong>
          </div>
        ) : null}
        {set.peakVelocity ? (
          <div>
            <div className="sf-muted">{t("devices.barSpeed.peak")}</div>
            <strong className="sf-steps-figure">{set.peakVelocity.toFixed(2)}<span className="sf-muted" style={{ fontSize: "0.8rem" }}> m/s</span></strong>
          </div>
        ) : null}
        {loss > 0 ? (
          <div>
            <div className="sf-muted">{t("devices.barSpeed.velocityLoss")}</div>
            <strong className="sf-steps-figure">{loss}<span className="sf-muted" style={{ fontSize: "0.8rem" }}> %</span></strong>
          </div>
        ) : null}
      </div>

      <div className="sf-steps-chart sf-vel-chart" aria-hidden="true" style={{ "--sf-lift": liftInk } as CSSProperties}>
        {means.map((velocity, index) => {
          const peakV = peaks[index];
          return (
            <div
              key={index}
              className="sf-vel-col"
              title={`${t("devices.barSpeed.rep", { n: index + 1 })}: ${velocity.toFixed(2)} m/s${
                peakV ? ` · ${t("devices.barSpeed.peak")} ${peakV.toFixed(2)}` : ""
              }`}
            >
              {peakV ? (
                <div className="sf-vel-peak" style={{ bottom: `${Math.round((peakV / ceiling) * 100)}%` }} />
              ) : null}
              <div className="sf-vel-mean" style={{ height: `${Math.round((velocity / ceiling) * 100)}%` }} />
            </div>
          );
        })}
      </div>

      <div className="sf-row" style={{ gap: "0.8rem", flexWrap: "wrap", fontSize: "0.8rem" }}>
        {means.map((velocity, index) => (
          <span key={index} className="sf-muted">
            {t("devices.barSpeed.rep", { n: index + 1 })} {velocity.toFixed(2)}
            {peaks[index] ? ` / ${peaks[index].toFixed(2)}` : ""} m/s
          </span>
        ))}
      </div>
    </div>
  );
}

/** A number without a pointless decimal. */
function fmt(value) {
  return Number.isInteger(value) ? String(value) : String(Math.round(value * 10) / 10);
}

/** Where a set came from, in the reader's language: StrongFish, or a provider. */
function barSpeedSource(t, source) {
  if (source === "strongfish") return t("devices.barSpeed.sourceSelf");
  if (source === "session") return t("devices.barSpeed.sourceSession");
  const label = t(`devices.provider.${source}`);
  return label === `devices.provider.${source}` ? source : label;
}

/** An API error as a line of text, without pulling in the toast helper here. */
function tErrorText(t, error) {
  return error?.response?.data?.message || t("errors.generic");
}
