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
      securityContext:
        runAsNonRoot: true
        seccompProfile:
          type: RuntimeDefault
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
        - name: migrations
          configMap:
            name: __CONFIG_MAP_NAME__
            defaultMode: 0444
