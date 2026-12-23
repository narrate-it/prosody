REVOKE EXECUTE ON FUNCTION public.amos_operation_uuid7(uuid), public.amos_operation_invocation_guard(), public.amos_operation_require_completion() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public.amos_operation_uuid7(uuid) TO prosody_runtime;
GRANT SELECT(created_at), INSERT(id,installation_id,application_id,environment_id,workspace_id,actor_kind,actor_id,action,resource_type,resource_id,outcome,correlation_id,attributes,operation_id,created_at) ON public.amos_security_audit_events TO prosody_runtime;
GRANT SELECT ON public.amos_operation_installation_capacity TO prosody_runtime;
GRANT SELECT, UPDATE(used_bytes) ON public.amos_operation_actor_capacity,public.amos_operation_workspace_capacity TO prosody_runtime;
GRANT SELECT, INSERT, UPDATE(state,result_kind,result_json,result_sha256,reserved_bytes,completed_at) ON public.amos_operation_invocations TO prosody_runtime;
GRANT SELECT, UPDATE(used_records) ON public.amos_mcp_oauth_capacity TO prosody_runtime;
GRANT SELECT, INSERT, DELETE, UPDATE(body) ON public.amos_mcp_oauth_records TO prosody_runtime;
GRANT SELECT, INSERT, UPDATE(revoked_at) ON public.amos_mcp_native_basis TO prosody_runtime;
GRANT INSERT(id,workspace_id,incarnation,version,title) ON public.app_briefing_resources TO prosody_runtime;
GRANT INSERT(item_id,workspace_id,job_id,payload) ON public.app_agent_sources TO prosody_runtime;
GRANT SELECT ON public.app_agent_sources TO prosody_operations;

INSERT INTO public.amos_mcp_oauth_capacity(installation_id,application_id,environment_id,maximum_records)
SELECT installation_id,application_id,environment_id,4096 FROM public.amos_runtime_binding;

-- AMOS reserves logical bytes for idempotency records, separate from the shared provider budget.
SELECT public.amos_operation_install_capacity(installation_id,17179869184) FROM public.amos_runtime_binding;
