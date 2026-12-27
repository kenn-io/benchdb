DROP INDEX IF EXISTS public.ix_user_oidc_identity;

ALTER TABLE public."user"
    DROP COLUMN IF EXISTS oidc_subject,
    DROP COLUMN IF EXISTS oidc_issuer,
    DROP COLUMN IF EXISTS session_version,
    DROP COLUMN IF EXISTS disabled_at;
