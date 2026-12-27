ALTER TABLE public."user"
    ADD COLUMN disabled_at timestamp without time zone,
    ADD COLUMN session_version bigint DEFAULT 0 NOT NULL,
    ADD COLUMN oidc_issuer text,
    ADD COLUMN oidc_subject text;

CREATE UNIQUE INDEX ix_user_oidc_identity
    ON public."user" (oidc_issuer, oidc_subject)
    WHERE oidc_issuer IS NOT NULL AND oidc_subject IS NOT NULL;

-- A code is good only while the account's version is the one it was issued for.
ALTER TABLE public.cli_login_code
    ADD COLUMN session_version bigint DEFAULT 0 NOT NULL;
