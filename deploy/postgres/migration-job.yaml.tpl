apiVersion: batch/v1
kind: Job
metadata:
  name: __JOB_NAME__
  namespace: __NAMESPACE__
  labels:
    app.kubernetes.io/name: sandtrap-migration
    app.kubernetes.io/part-of: sandtrap
  annotations:
    sandtrap.dev/migration-bundle-sha256: "__BUNDLE_SHA__"
    sandtrap.dev/migration-runner-id: "__RUNNER_ID__"
spec:
  activeDeadlineSeconds: 180
  backoffLimit: 0
  ttlSecondsAfterFinished: 86400
  template:
    metadata:
      labels:
        app.kubernetes.io/name: sandtrap-migration
        app.kubernetes.io/part-of: sandtrap
      annotations:
        sandtrap.dev/migration-bundle-sha256: "__BUNDLE_SHA__"
        sandtrap.dev/migration-runner-id: "__RUNNER_ID__"
    spec:
      automountServiceAccountToken: false
      restartPolicy: Never
      imagePullSecrets:
        - name: ghcr-pull
      securityContext:
        runAsNonRoot: true
        runAsUser: 65532
        runAsGroup: 65532
        fsGroup: 65532
        seccompProfile:
          type: RuntimeDefault
      initContainers:
        - name: stage-migrations
          image: ghcr.io/cloudnative-pg/postgresql:17-standard-trixie@sha256:6b7e6a1267254902840efa9936bbeb0a398a79b5b9cb2e82218e4a92b602e97c
          imagePullPolicy: IfNotPresent
          command: ["/bin/bash", "-ceu"]
          args:
            - |
              cp /source/*.sql /migrations/
              chmod 0444 /migrations/*.sql
          securityContext:
            allowPrivilegeEscalation: false
            capabilities:
              drop: ["ALL"]
            readOnlyRootFilesystem: true
          resources:
            requests:
              cpu: 10m
              memory: 16Mi
            limits:
              cpu: 100m
              memory: 64Mi
          volumeMounts:
            - name: migration-source
              mountPath: /source
              readOnly: true
            - name: migrations
              mountPath: /migrations
      containers:
        - name: migrate
          image: __IMAGE__
          imagePullPolicy: IfNotPresent
          args: ["migrate", "--dir", "/migrations", "--lock-timeout", "60s"]
          env:
            - name: PGHOST
              value: sandtrap-postgresql-rw
            - name: PGPORT
              value: "5432"
            - name: PGDATABASE
              value: sandtrap_control
            - name: PGSSLMODE
              value: require
            - name: PGUSER
              valueFrom:
                secretKeyRef:
                  name: sandtrap-postgresql-migrator
                  key: username
            - name: PGPASSWORD
              valueFrom:
                secretKeyRef:
                  name: sandtrap-postgresql-migrator
                  key: password
          securityContext:
            allowPrivilegeEscalation: false
            capabilities:
              drop: ["ALL"]
            readOnlyRootFilesystem: true
          resources:
            requests:
              cpu: 25m
              memory: 32Mi
            limits:
              cpu: 250m
              memory: 128Mi
          volumeMounts:
            - name: migrations
              mountPath: /migrations
              readOnly: true
      volumes:
        - name: migration-source
          configMap:
            name: __CONFIG_MAP_NAME__
            defaultMode: 0444
        - name: migrations
          emptyDir: {}
