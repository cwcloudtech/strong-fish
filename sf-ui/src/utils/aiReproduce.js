/**
 * The "request to reproduce" text of an AI call: a curl command, then the same
 * as plain "METHOD URL", "Name: value" lines and the body, for Postman.
 *
 * Shared by a connection test (global/ai-instruct-3: static secrets as <...>
 * placeholders, an OIDC Bearer in clear) and a failed chat prompt
 * (global/ai-instruct-5: every secret already ******* by the API).
 */

/** A shell single-quoted string. */
export function shellQuote(value) {
  return `'${String(value).replace(/'/g, "'\\''")}'`;
}

/** A body pretty-printed when it is JSON, as is otherwise. */
export function prettyBody(body) {
  if (!body) return "";
  try {
    return JSON.stringify(JSON.parse(body), null, 2);
  } catch {
    return body;
  }
}

/**
 * The text of one traced request ({method, url, headers, body}), with an
 * optional comment line above it per entry of `notes`.
 */
export function requestText(request, t, notes = []) {
  const headers = Object.entries(request.headers || {});
  const curl = [
    `curl -X ${request.method} ${shellQuote(request.url)}`,
    ...headers.map(([name, value]) => `  -H ${shellQuote(`${name}: ${value}`)}`),
    request.body ? `  --data-raw ${shellQuote(request.body)}` : null,
  ]
    .filter(Boolean)
    .join(" \\\n");
  const raw = [
    `${request.method} ${request.url}`,
    ...headers.map(([name, value]) => `${name}: ${value}`),
    "",
    prettyBody(request.body),
  ].join("\n");
  return [...notes.filter(Boolean).map((note) => `# ${note}`), curl, "", `# ${t("ai.test.postman")}`, raw].join(
    "\n"
  );
}

/**
 * The request to reproduce of a failed chat prompt, from the API's error body
 * ({request?, token_request?}); null when it carries neither (a failure that
 * was not the provider's).
 */
export function chatReproduceText(data, t) {
  if (!data) return null;
  if (data.token_request) return requestText(data.token_request, t, [t("ai.test.tokenRequest")]);
  if (data.request) return requestText(data.request, t);
  return null;
}
