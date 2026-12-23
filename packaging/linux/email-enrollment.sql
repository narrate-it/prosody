-- Run as schema owner with psql -v runtime_role=... before enabling enrollment.
BEGIN;
CREATE TABLE public.identity_email_enrollments (
    person_id uuid PRIMARY KEY,
    email_id uuid UNIQUE NOT NULL,
    FOREIGN KEY (email_id, person_id) REFERENCES public.identity_emails(id, person_id)
);
REVOKE ALL ON public.identity_email_enrollments FROM PUBLIC;
GRANT SELECT, INSERT ON public.identity_email_enrollments TO :"runtime_role";
COMMIT;
