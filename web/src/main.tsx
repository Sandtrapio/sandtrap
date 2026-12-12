import { createRoot } from 'react-dom/client';
import App from './App';
import './theme.css';
import './styles.css';

// No StrictMode: it would run the effect twice in development and fetch twice per load.
createRoot(document.getElementById('root')!).render(<App />);
