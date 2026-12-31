import React from 'react';
import ReactDOM from 'react-dom/client';
import { createBrowserRouter, RouterProvider } from 'react-router';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import App from './App';
import { watchHeaderEdge } from './header-edge';
import { recoverOverloaded, retryDelay, retryOnReconnect, retryOverloaded } from './read-retry';
import './shared.css';
import './earlier-pages.css';
import './styles.css';
import './review-states.css';
import './queue-card.css';

const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      retry: retryOverloaded,
      retryDelay,
      refetchInterval: recoverOverloaded,
      refetchOnWindowFocus: false,
      refetchOnReconnect: retryOnReconnect,
    },
  },
});
export const router = createBrowserRouter([{ path: '*', element: <App /> }]);
const root = document.getElementById('root')!;
watchHeaderEdge(document.documentElement, root);
ReactDOM.createRoot(root).render(
  <React.StrictMode>
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  </React.StrictMode>,
);
