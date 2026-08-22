apiVersion: batch/v1
kind: Job
metadata:
  name: __JOB_NAME__
  namespace: __NAMESPACE__
  annotations:
    sandtrap.dev/restore-contract-sha256: __CONTRACT_SHA__
spec:
  backoffLimit: 0
  activeDeadlineSeconds: 900
  ttlSecondsAfterFinished: 604800
  template:
    metadata:
      labels:
        app.kubernetes.io/name: sandtrap-postgresql-restore-drill
    spec:
      restartPolicy: Never
      automountServiceAccountToken: false
      securityContext:
        runAsNonRoot: true
        runAsUser: 26
        runAsGroup: 26
        fsGroup: 26
        seccompProfile:
          type: RuntimeDefault
      containers:
        - name: restore
          image: ghcr.io/cloudnative-pg/postgresql:17-standard-trixie@sha256:6b7e6a1267254902840efa9936bbeb0a398a79b5b9cb2e82218e4a92b602e97c
          imagePullPolicy: IfNotPresent
          command: ["/bin/bash", "-ceu"]
          args:
            - |
              started=$(date +%s)
              artifact=$(find /backups -maxdepth 1 -type f -name 'sandtrap_control-*.dump' | LC_ALL=C sort | tail -n 1)
              test -n "$artifact"
              test -f "${artifact}.sha256"
              (cd /backups && sha256sum --check "$(basename "${artifact}.sha256")")
              mkdir -p /work/socket
              initdb -D /work/data -U postgres --auth=trust --no-locale >/dev/null
              trap 'phase_status=$?; pg_ctl -D /work/data -m fast stop >/dev/null 2>&1 || true; if ((phase_status)); then tail -n 50 /work/postgres.log >&2 || true; fi; exit "$phase_status"' EXIT
              pg_ctl -D /work/data -l /work/postgres.log -o "-k /work/socket" -w start >/dev/null
              psql -h /work/socket -U postgres -d postgres -v ON_ERROR_STOP=1 <<'SQL'
              CREATE ROLE sandtrap_migrator LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
              CREATE ROLE sandtrap_controller LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
              CREATE ROLE sandtrap_backup LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
              CREATE DATABASE sandtrap_control OWNER sandtrap_migrator;
              SQL
              pg_restore -h /work/socket -U postgres -d sandtrap_control \
                --exit-on-error --no-owner --no-acl --role=sandtrap_migrator "$artifact"
              psql -h /work/socket -U postgres -d sandtrap_control \
                --file=/contract/role-contract.sql >/dev/null
              psql -h /work/socket -U sandtrap_controller -d sandtrap_control \
                --file=/contract/privilege-check.sql >/dev/null
              migration_count=$(psql -h /work/socket -U postgres -d sandtrap_control -Atc \
                "SELECT count(*) FROM schema_migrations WHERE checksum ~ '^[0-9a-f]{64}$'")
              object_check=$(psql -h /work/socket -U postgres -d sandtrap_control -Atc \
                "SELECT to_regclass('public.sandboxes') IS NOT NULL
                       AND to_regclass('public.lifecycle_operations') IS NOT NULL
                       AND (SELECT count(*) > 0 FROM pg_constraint WHERE contype='f' AND connamespace='public'::regnamespace)
                       AND (SELECT count(*) > 0 FROM pg_indexes WHERE schemaname='public')")
              test "$migration_count" -gt 0
              test "$object_check" = t
              duration=$(($(date +%s) - started))
              printf 'RESTORE_EVIDENCE backup=%s postgres_major=17 migration_count=%s duration_seconds=%s result=pass\n' \
                "$(basename "$artifact")" "$migration_count" "$duration"
          resources:
            requests:
              cpu: 100m
              memory: 256Mi
            limits:
              cpu: "1"
              memory: 1Gi
          securityContext:
            allowPrivilegeEscalation: false
            capabilities:
              drop: ["ALL"]
          volumeMounts:
            - name: backups
              mountPath: /backups
              readOnly: true
            - name: contract
              mountPath: /contract
              readOnly: true
            - name: work
              mountPath: /work
      volumes:
        - name: backups
          persistentVolumeClaim:
            claimName: sandtrap-postgresql-backups
        - name: contract
          configMap:
            name: __CONFIG_MAP_NAME__
        - name: work
          emptyDir: {}
