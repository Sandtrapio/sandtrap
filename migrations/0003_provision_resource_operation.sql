-- Allow catalog resource provision operations used by Phase 3 fixture admission.
ALTER TABLE lifecycle_operations
    DROP CONSTRAINT lifecycle_operations_operation_type_check;

ALTER TABLE lifecycle_operations
    ADD CONSTRAINT lifecycle_operations_operation_type_check
    CHECK (operation_type IN ('create', 'reconcile', 'destroy', 'expire', 'provision_resource'));
