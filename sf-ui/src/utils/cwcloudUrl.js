/**
 * Where the "Create a CWCloud account" link points: the CWCloud console's
 * signup page.
 *
 * Same arrangement as the About link: the API serves the console root
 * (SF_CWCLOUD_CONSOLE_URL, as cwcloudConsoleUrl in /v1/config) so a deployment
 * can repoint it without a rebuild, and the build-time value is the fallback
 * for a client that rendered before the config arrived. A placeholder the
 * container never substituted (the variable unset at start) is treated as
 * unset rather than linked to.
 */
const DEFAULT_CONSOLE_URL = "https://console.cwcloud.tech";

function usable(value) {
  const trimmed = (value || "").trim();
  return trimmed && !trimmed.startsWith("${") ? trimmed : "";
}

export function cwcloudSignupUrl(config) {
  const base =
    usable(config?.cwcloudConsoleUrl) ||
    usable(process.env.REACT_APP_CWCLOUD_CONSOLE_URL) ||
    DEFAULT_CONSOLE_URL;
  return `${base.replace(/\/+$/, "")}/signup`;
}

export default cwcloudSignupUrl;
