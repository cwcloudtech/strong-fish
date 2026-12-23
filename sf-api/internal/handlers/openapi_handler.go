package handlers

import (
	"net/http"

	"strong-fish-api/internal/openapi"
)

// NewOpenAPIHandler serves the spec built once at startup (see
// openapi.Generate), not regenerated per request - the routes cannot change
// while the process is running.
func NewOpenAPIHandler(spec openapi.Spec) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, spec)
	}
}

const swaggerUIPage = `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1" />
  <title>StrongFish API</title>
  <link rel="icon" href="/v1/assets/logo.png" />
  <link rel="stylesheet" href="https://unpkg.com/swagger-ui-dist@5/swagger-ui.css" />
  <style>
    /* Swagger UI limits every field to 175px on a narrow window. */
    .swagger-ui .filter .operation-filter-input { max-width: none }
  </style>
</head>
<body>
  <div id="swagger-ui"></div>
  <script src="https://unpkg.com/swagger-ui-dist@5/swagger-ui-bundle.js"></script>
  <script>
    // Keeps the endpoints whose section, method, path or summary has every word, whatever
    // the case. A word of one or two letters is only looked for at the beginning of the
    // others: "ai" finds the AI section, not the emails.
    const opsFilter = (sections, phrase) => {
      const words = phrase.toLowerCase().split(/\s+/).filter(Boolean);
      const has = (text, word) => word.length > 2
        ? text.includes(word)
        : text.split(/[^\p{L}\p{N}]+/u).some((w) => w.startsWith(word));
      return sections
        .map((section, name) => section.update("operations", (operations) => operations.filter((o) => {
          const text = [name, o.get("method"), o.get("path"), o.getIn(["operation", "summary"])].join(" ").toLowerCase();
          return words.every((word) => has(text, word));
        })))
        .filter((section) => section.get("operations").size > 0);
    };
    window.onload = () => {
      window.ui = SwaggerUIBundle({
        url: "/openapi.json",
        dom_id: "#swagger-ui",
        filter: true,
        plugins: [{ fn: { opsFilter } }],
        onComplete: () => {
          const search = document.querySelector(".operation-filter-input");
          if (search) search.placeholder = "Filter by section or endpoint";
        },
      });
    };
  </script>
</body>
</html>
`

// ServeSwaggerUI serves the API's root: a Swagger UI pointed at
// /openapi.json, so hitting the API in a browser explains itself instead of
// answering 404.
func ServeSwaggerUI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(swaggerUIPage))
}
