-- A plain LiteLLM gateway as a provider a member can subscribe to.
--
-- The same gateway as 'litellm-oidc-pkjwt' (V30), without the OIDC
-- authentication: OpenAI's or Anthropic's API as the connection's standard
-- says, and an optional API key sent as a Bearer - no Authorization header at
-- all when the gateway needs none, or takes its key through an extra header.
--
-- Its own migration rather than an edit to V30: that one has shipped, and
-- Flyway checksums every applied file.
--
-- The format is new ('litellm') and the column has no CHECK to widen (see
-- V28). The standard lives in the connection's data JSONB (data.standard), the
-- key in data.token like every other provider's, so no table changes.
--
-- Position 7, right before 'LiteLLM + OIDC + PKJWT' (8): the slot CWCloud left
-- when V29 moved it to the top. No default address nor model, like V30: a
-- gateway is somebody's own deployment. No keyHint either: the form says the
-- key is optional in the member's language.
INSERT INTO ai_providers (name, format, base_url, default_model, position, data) VALUES
    ('litellm', 'litellm', '', '', 7,
        jsonb_build_object(
        'label', 'LiteLLM',
        'models', jsonb_build_array()
    ))
ON CONFLICT (name) DO UPDATE SET
    format = EXCLUDED.format,
    base_url = EXCLUDED.base_url,
    default_model = EXCLUDED.default_model,
    position = EXCLUDED.position,
    data = EXCLUDED.data,
    updated_at = now();
