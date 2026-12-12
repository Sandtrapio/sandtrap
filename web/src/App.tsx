import { useEffect, useState } from 'react';
import { fetchStatus, type Result } from './api';
import StatusPage from './StatusPage';

// One request per page load. There is no polling: Refresh reloads the page.
export default function App() {
  const [result, setResult] = useState<Result | null>(null);

  useEffect(() => {
    let live = true;
    fetchStatus().then((r) => {
      if (live) setResult(r);
    });
    return () => {
      live = false;
    };
  }, []);

  return <StatusPage result={result} />;
}
