apiVersion: batch/v1
kind: Job
metadata:
  name: __JOB_NAME__
  namespace: __NAMESPACE__
  annotations:
    sandtrap.dev/privilege-contract-sha256: __CONTRACT_SHA__
spec:
  backoffLimit: 0
  activeDeadlineSeconds: 180
  ttlSecondsAfterFinished: 86400
  template:
    metadata:
      labels:
        app.kubernetes.io/name: sandtrap-postgresql-privilege-check
    spec:
      restartPolicy: Never
      automountServiceAccountToken: false
      securityContext:
        runAsNonRoot: true
        seccompProfile:
          type: RuntimeDefault
      containers:
        - name: verify
          image: __IMAGE__
          imagePullPolicy: IfNotPresent
          command: ["psql"]
          args: ["--file=/contract/privilege-check.sql"]
          env:
            - name: PGHOST
              value: sandtrap-postgresql-rw
            - name: PGPORT
              value: "5432"
            - name: PGDATABASE
              value: sandtrap_control
            - name: PGUSER
              valueFrom:
                secretKeyRef:
                  name: sandtrap-postgresql-controller
                  key: username
            - name: PGPASSWORD
              valueFrom:
                secretKeyRef:
                  name: sandtrap-postgresql-controller
                  key: password
            - name: PGSSLMODE
              value: require
          resources:
            requests:
              cpu: 25m
              memory: 32Mi
            limits:
              cpu: 250m
              memory: 128Mi
          securityContext:
            allowPrivilegeEscalation: false
            capabilities:
              drop: ["ALL"]
            readOnlyRootFilesystem: true
          volumeMounts:
            - name: contract
              mountPath: /contract
              readOnly: true
            - name: tmp
              mountPath: /tmp
      volumes:
        - name: contract
          configMap:
            name: __CONFIG_MAP_NAME__
        - name: tmp
          emptyDir: {}
