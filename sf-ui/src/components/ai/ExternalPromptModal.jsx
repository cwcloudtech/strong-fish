import { useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { toast } from "react-toastify";
import { FiAlertTriangle, FiCopy } from "react-icons/fi";

import Modal from "../common/Modal";
import { ErrorMessage, Spinner } from "../common/Feedback";
import toastOptions from "../../utils/toastOptions";
import { ai as aiApi } from "../../api/services";
import { externalPromptDocUrl } from "../../utils/aboutUrl";
import { useAuth } from "../../context/AuthContext";
import { useI18n } from "../../i18n/I18nContext";

// Each request expires the key of the previous one: they run one after the
// other, so that the prompt shown last is the one whose key works, and a
// dialog closed before its turn creates no key.
let queue = Promise.resolve();

/**
 * The beginning of a prompt to paste in any chat, which can then use the
 * member's account through the MCP server with plain HTTP requests. The API
 * gives it with a new 24-hour key each time the dialog is opened.
 */
export default function ExternalPromptModal({ onClose }) {
  const { t, locale } = useI18n();
  const { config } = useAuth();
  const [template, setTemplate] = useState(null);
  const [error, setError] = useState(null);

  useEffect(() => {
    let left = false;
    setTemplate(null);
    setError(null);
    queue = queue.then(async () => {
      if (left) return;
      try {
        const prompt = await aiApi.externalPrompt(locale);
        if (!left) setTemplate(prompt);
      } catch (err) {
        if (!left) setError(err);
      }
    });
    return () => {
      left = true;
    };
  }, [locale]);

  const copy = () => {
    if (!navigator.clipboard?.writeText) {
      toast.error(t("errors.copyFailed"), toastOptions);
      return;
    }
    navigator.clipboard
      .writeText(template.prompt)
      .then(() => toast.success(t("common.copied"), toastOptions))
      .catch(() => toast.error(t("errors.copyFailed"), toastOptions));
  };

  return (
    <Modal title={t("ai.externalPrompt.title")} onClose={onClose} wide>
      <p className="sf-muted" style={{ marginTop: 0 }}>
        {t("ai.externalPrompt.intro")}{" "}
        <a href={externalPromptDocUrl(config, locale)} target="_blank" rel="noopener noreferrer">
          {t("ai.externalPrompt.learnMore")}
        </a>
      </p>

      <ErrorMessage error={error} />
      {!template && !error ? <Spinner /> : null}

      {template ? (
        <>
          <div className="sf-notice sf-notice-warning sf-external-prompt-warning">
            <FiAlertTriangle aria-hidden="true" />
            <span>
              {t("ai.externalPrompt.warning", { name: template.keyName })}{" "}
              {t("ai.externalPrompt.expiration", {
                date: new Date(template.expiresAt).toLocaleString(locale, { dateStyle: "medium", timeStyle: "short" }),
              })}{" "}
              <Link to="/dashboard/api-keys">{t("ai.externalPrompt.manageKeys")}</Link>
            </span>
          </div>
          {/* The prompt is in English or French, whatever the page's direction. */}
          <div className="sf-external-prompt" dir="ltr">
            <div className="sf-external-prompt-bar">
              <span>markdown</span>
              <button type="button" className="sf-console-copy" onClick={copy}>
                <FiCopy /> {t("common.copy")}
              </button>
            </div>
            <pre>
              <code>{template.prompt}</code>
            </pre>
          </div>
        </>
      ) : null}
    </Modal>
  );
}
