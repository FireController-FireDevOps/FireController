import React from 'react';
import ReactDOM from 'react-dom/client';
import { createBrowserRouter, RouterProvider } from 'react-router';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import App from './App';
import { ApiError } from './api';
import './styles.css';
import './review-states.css';
import './queue-card.css';

// A read the service refused as overloaded (503) is retried twice after a
// short pause; anything else fails at once. Without this, one refused read
// left part of a page loading until the next refresh (21 Dec 2026).
const retryOverloaded = (failures: number, error: unknown) =>
  failures < 2 && error instanceof ApiError && error.status === 503 && error.code === 'overloaded';
const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      retry: retryOverloaded,
      retryDelay: (failures) => 750 * (failures + 1),
      refetchOnWindowFocus: false,
      refetchOnReconnect: false,
    },
  },
});
const router = createBrowserRouter([{ path: '*', element: <App /> }]);
ReactDOM.createRoot(document.getElementById('root')!).render(
  <React.StrictMode>
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  </React.StrictMode>,
);
