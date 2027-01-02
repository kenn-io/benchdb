-- Enforce case-insensitive uniqueness on user email addresses.
-- Existing rows whose emails differ only in letter case are merged into one
-- canonical account unless two rows in the group are bound to different OIDC
-- identities, which requires operator intervention.
DO $$
DECLARE
    conflicting text;
BEGIN
    SELECT string_agg(lower_email, ', ' ORDER BY lower_email)
    INTO conflicting
    FROM (
        SELECT lower(email) AS lower_email
        FROM public."user"
        WHERE oidc_issuer IS NOT NULL OR oidc_subject IS NOT NULL
        GROUP BY lower(email)
        HAVING count(*) > 1
    ) conflicts;

    IF conflicting IS NOT NULL THEN
        RAISE EXCEPTION 'cannot merge duplicate user emails bound to different OIDC identities: %', conflicting;
    END IF;

    CREATE TEMP TABLE _user_email_merges (
        drop_id character varying(50) PRIMARY KEY,
        keep_id character varying(50) NOT NULL,
        lower_email text NOT NULL
    ) ON COMMIT DROP;

    INSERT INTO _user_email_merges (drop_id, keep_id, lower_email)
    WITH ranked AS (
        SELECT
            id,
            lower(email) AS lower_email,
            row_number() OVER (
                PARTITION BY lower(email)
                ORDER BY (oidc_issuer IS NOT NULL) DESC, id ASC
            ) AS rn
        FROM public."user"
    )
    SELECT d.id, k.id, d.lower_email
    FROM ranked d
    JOIN ranked k ON k.lower_email = d.lower_email AND k.rn = 1
    WHERE d.rn > 1;

    -- If any row in a merged group was disabled, keep the survivor disabled,
    -- advance its session version, and revoke tokens brought over from active
    -- duplicates so a later re-enable does not restore pre-disable tokens.
    WITH disabled_groups AS (
        SELECT
            m.keep_id,
            min(u.disabled_at) AS earliest_disabled_at,
            max(u.session_version) AS max_session_version
        FROM (SELECT DISTINCT keep_id, lower_email FROM _user_email_merges) m
        JOIN public."user" u ON lower(u.email) = m.lower_email
        GROUP BY m.keep_id
        HAVING bool_or(u.disabled_at IS NOT NULL)
    )
    UPDATE public."user" u
    SET
        disabled_at = COALESCE(u.disabled_at, dg.earliest_disabled_at),
        session_version = GREATEST(u.session_version, dg.max_session_version) + 1
    FROM disabled_groups dg
    WHERE u.id = dg.keep_id;

    UPDATE public.api_token t
    SET user_id = m.keep_id
    FROM _user_email_merges m
    WHERE t.user_id = m.drop_id;

    UPDATE public.api_token t
    SET revoked_at = COALESCE(t.revoked_at, u.disabled_at)
    FROM public."user" u
    WHERE t.user_id = u.id
      AND u.disabled_at IS NOT NULL
      AND u.id IN (SELECT keep_id FROM _user_email_merges);

    UPDATE public.alert_rule r
    SET user_id = m.keep_id
    FROM _user_email_merges m
    WHERE r.user_id = m.drop_id;

    DELETE FROM public.cli_login_code c
    USING _user_email_merges m
    WHERE c.user_id = m.drop_id;

    DELETE FROM public."user" u
    USING _user_email_merges m
    WHERE u.id = m.drop_id;
END $$;

CREATE UNIQUE INDEX ix_user_email_lower ON public."user" USING btree (lower(email));
DROP INDEX public.ix_user_email;
