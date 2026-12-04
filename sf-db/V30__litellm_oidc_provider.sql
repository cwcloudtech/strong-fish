-- An AI gateway (typically LiteLLM) behind an OIDC authorization server, as a
-- provider a member can subscribe to.
--
-- It authenticates with no API key: the API obtains a Bearer access token by
-- the client credentials grant, the client signing a JWT assertion with its own
-- private key (private_key_jwt, RFC 7523), from a PKCS#12 bundle or a
-- credentials JSON pasted in the form. The gateway then speaks OpenAI's or
-- Anthropic's API, which the connection picks (its "standard").
--
-- The format is new ('litellm-oidc-pkjwt'), and the column has no CHECK to
-- widen (see V28). Its settings live in the connection's data JSONB
-- (data.oidc, plus the write-only data.oidcCredentials and
-- data.oidcP12Password beside data.token), so no table changes.
--
-- No default address nor model: a gateway is somebody's own deployment and
-- serves whatever models its operator named, so both are the member's to type.
INSERT INTO ai_providers (name, format, base_url, default_model, position, data) VALUES
    ('litellm-oidc-pkjwt', 'litellm-oidc-pkjwt', '', '', 8,
        jsonb_build_object(
        'label', 'LiteLLM + OIDC + PKJWT',
        'models', jsonb_build_array()
    ))
ON CONFLICT (name) DO UPDATE SET
    format = EXCLUDED.format,
    base_url = EXCLUDED.base_url,
    default_model = EXCLUDED.default_model,
    data = EXCLUDED.data,
    updated_at = now();
