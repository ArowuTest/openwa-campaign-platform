'use client';

import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react';

import { APIError, apiRequest, sessionRevalidationEvent } from '../lib/api';
import type { SessionContext } from '../lib/session';

type AuthStatus = 'loading' | 'authenticated' | 'anonymous';

type AuthContextValue = {
  status: AuthStatus;
  session?: SessionContext;
  error?: string;
  refresh: () => Promise<SessionContext | undefined>;
  logout: () => Promise<void>;
};

const AuthContext = createContext<AuthContextValue | undefined>(undefined);

export function AuthProvider({ children }: { children: React.ReactNode }) {
  const [status, setStatus] = useState<AuthStatus>('loading');
  const [session, setSession] = useState<SessionContext>();
  const [error, setError] = useState<string>();

  const generation = useRef(0);

  const refresh = useCallback(async () => {
    const request = ++generation.current;
    try {
      const next = await apiRequest<SessionContext>('/v1/auth/me');
      if (request !== generation.current) return undefined;
      setSession(next);
      setStatus('authenticated');
      setError(undefined);
      return next;
    } catch (cause) {
      if (request !== generation.current) return undefined;
      setSession(undefined);
      setStatus('anonymous');
      setError(cause instanceof APIError && cause.status === 401
        ? undefined
        : cause instanceof Error ? cause.message : 'Authentication context is unavailable.');
      return undefined;
    }
  }, []);

  const invalidateRefresh = useCallback(() => {
    generation.current++;
  }, []);

  useEffect(() => {
    let cancelled = false;
    function revalidate() {
      void refresh();
    }
    window.addEventListener(sessionRevalidationEvent, revalidate);
    void Promise.resolve().then(() => {
      if (!cancelled) return refresh();
    });
    return () => {
      cancelled = true;
      window.removeEventListener(sessionRevalidationEvent, revalidate);
      invalidateRefresh();
    };
  }, [refresh, invalidateRefresh]);

  const logout = useCallback(async () => {
    await apiRequest<void>('/v1/auth/logout', { method: 'POST' });
    invalidateRefresh();
    setSession(undefined);
    setStatus('anonymous');
    setError(undefined);
  }, [invalidateRefresh]);

  const value = useMemo<AuthContextValue>(() => ({ status, session, error, refresh, logout }), [status, session, error, refresh, logout]);
  return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>;
}

export function useAuth(): AuthContextValue {
  const value = useContext(AuthContext);
  if (!value) throw new Error('useAuth must be used inside AuthProvider');
  return value;
}
