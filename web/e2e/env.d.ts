// The suite reads only process.env (APP_URL, MOCK_URL). Declared here so the package needs no @types/node.
declare const process: { env: Record<string, string | undefined> };
