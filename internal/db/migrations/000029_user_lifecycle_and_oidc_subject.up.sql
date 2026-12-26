ALTER TABLE public."user"
    ADD COLUMN disabled_at timestamp without time zone,
    ADD COLUMN sessions_valid_after timestamp without time zone,
    ADD COLUMN oidc_issuer text,
    ADD COLUMN oidc_subject text;

CREATE UNIQUE INDEX ix_user_oidc_identity
    ON public."user" (oidc_issuer, oidc_subject)
    WHERE oidc_issuer IS NOT NULL AND oidc_subject IS NOT NULL;
