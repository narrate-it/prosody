CREATE TABLE public.app_agent_sources (
 item_id uuid PRIMARY KEY REFERENCES public.app_briefing_resources(id),
 workspace_id uuid NOT NULL,
 job_id uuid NOT NULL UNIQUE,
 payload bytea NOT NULL CHECK (octet_length(payload) BETWEEN 1 AND 65536)
);
REVOKE ALL ON public.app_agent_sources FROM PUBLIC;
