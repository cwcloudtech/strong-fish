import { useNavigate } from "react-router-dom";
import { FiExternalLink, FiSettings } from "react-icons/fi";

import Modal from "../common/Modal";
import { cwcloudSignupUrl } from "../../utils/cwcloudUrl";
import { useAuth } from "../../context/AuthContext";
import { useI18n } from "../../i18n/I18nContext";

/** Where the AI subscriptions card sits, for the dialog's first action. */
export const AI_SUBSCRIPTIONS_PATH = "/dashboard/settings#ai-subscriptions";

/**
 * "Add an AI subscription first": shown instead of sending a question that
 * has no subscription to go through.
 *
 * Two ways out, because there are two kinds of member here: one who already
 * has a key somewhere and only needs the screen to paste it into, and one who
 * has none - for them, a CWCloud account (the first provider in the picker) is
 * the shortest road to one. The question they typed is left where it was.
 */
export default function NoAiSubscriptionModal({ onClose }) {
  const { t } = useI18n();
  const { config } = useAuth();
  const navigate = useNavigate();

  return (
    <Modal
      title={t("ai.noSubscriptionTitle")}
      onClose={onClose}
      actions={
        <>
          <a
            className="sf-button sf-button-secondary"
            href={cwcloudSignupUrl(config)}
            target="_blank"
            rel="noreferrer"
          >
            <FiExternalLink /> {t("ai.createCwcloudAccount")}
          </a>
          <button
            type="button"
            className="sf-button"
            onClick={() => {
              onClose?.();
              navigate(AI_SUBSCRIPTIONS_PATH);
            }}
          >
            <FiSettings /> {t("ai.goToSubscriptions")}
          </button>
        </>
      }
    >
      <p style={{ margin: 0 }}>{t("ai.noSubscriptionMessage")}</p>
    </Modal>
  );
}
