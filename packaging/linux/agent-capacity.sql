-- Run as the installation owner after enrollment to provision replay storage
-- for personal destinations. Never grant allocator functions to runtime roles.
BEGIN;
SET LOCAL lock_timeout='5s';
SET LOCAL statement_timeout='30s';
DO $$
DECLARE r record;
BEGIN
 FOR r IN SELECT b.installation_id,b.application_id,b.environment_id,w.personal_owner_id,w.id
 FROM public.amos_runtime_binding b JOIN public.workspaces w USING (installation_id,application_id)
 WHERE w.kind='personal' AND w.state='active'
 ORDER BY w.personal_owner_id
 LOOP
 PERFORM public.amos_operation_allocate_actor(r.installation_id,r.application_id,r.environment_id,'person',r.personal_owner_id,4194304);
 PERFORM public.amos_operation_allocate_workspace(r.installation_id,r.application_id,r.environment_id,'person',r.personal_owner_id,r.id,4194304);
 END LOOP;
END $$;
COMMIT;
