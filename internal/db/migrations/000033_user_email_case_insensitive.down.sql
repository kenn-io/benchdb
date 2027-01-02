CREATE UNIQUE INDEX ix_user_email ON public."user" USING btree (email);
DROP INDEX public.ix_user_email_lower;
