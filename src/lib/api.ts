import type { AnalyticsSnapshot } from "./types";

export interface ProfileSnapshot {
  version?: number;
  local?: Record<string, string>;
  session?: Record<string, string>;
  cookies?: string;
  indexedDB?: Record<string, unknown>;
  caches?: Record<string, unknown>;
}

const API_ORIGIN = ((import.meta.env.VITE_NORAV_API_ORIGIN as string | undefined) ?? "").replace(/\/$/, "");

function apiURL(path: string): string {
  return API_ORIGIN ? `${API_ORIGIN}${path}` : path;
}

export async function checkSession(): Promise<{ authenticated: boolean; role: "owner" | "friend" | null }> {
  const response = await fetch(apiURL("/api/auth/session"), { credentials: "include" });
  if (!response.ok) throw new Error("Session check failed.");
  const result = await response.json() as { authenticated: boolean; role?: "owner" | "friend" };
  return { authenticated: result.authenticated, role: result.authenticated ? result.role ?? "owner" : null };
}

export async function loginWithKey(accessKey: string): Promise<string | null> {
  const response = await fetch(apiURL("/api/auth/login"), {
    method: "POST",
    credentials: "include",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ accessKey }),
  });
  const result = await response.json() as { error?: string; authenticated?: boolean };
  if (!response.ok || !result.authenticated) {
    return result.error || "Unable to unlock NoRav.";
  }
  return null;
}

export async function loginWithPIN(pin: string): Promise<string | null> {
  const response = await fetch(apiURL("/api/auth/friend"), {
    method: "POST", credentials: "include",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ pin }),
  });
  const result = await response.json() as { error?: string; authenticated?: boolean };
  if (!response.ok || !result.authenticated) return result.error || "Unable to open friend access.";
  return null;
}

export async function createProxySession(url: string): Promise<string> {
  const response = await fetch(apiURL("/api/proxy/session"), {
    method: "POST",
    credentials: "include",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ url }),
  });
  const result = await response.json() as { url?: string; error?: string };
  if (!response.ok || !result.url) {
    throw new Error(result.error || "The proxy engine could not open this website.");
  }
  return result.url;
}

export async function logoutSession(): Promise<void> {
  await fetch(apiURL("/api/auth/logout"), {
    method: "POST",
    credentials: "include",
  });
}

export async function fetchAnalytics(): Promise<AnalyticsSnapshot> {
  const response = await fetch(apiURL("/api/analytics"), { credentials: "include" });
  if (!response.ok) throw new Error("Analytics are unavailable.");
  return response.json() as Promise<AnalyticsSnapshot>;
}

export async function checkGateway(): Promise<boolean> {
  try {
    const response = await fetch(apiURL("/api/health"), { cache: "no-store" });
    return response.ok;
  } catch {
    return false;
  }
}

function profileURL(site: string): string {
  return apiURL(`/api/profile?site=${encodeURIComponent(site)}`);
}

function profileHeaders(token: string): HeadersInit {
  return { "Content-Type": "application/json", "X-NoRav-Profile-Token": token };
}

export async function getProfile(site: string, token: string): Promise<ProfileSnapshot | null> {
  const response = await fetch(profileURL(site), {
    credentials: "include",
    headers: profileHeaders(token),
  });
  if (!response.ok) throw new Error("Saved website state is unavailable.");
  const result = await response.json() as { state?: ProfileSnapshot | null };
  return result.state ?? null;
}

export async function saveProfile(site: string, token: string, state: ProfileSnapshot): Promise<void> {
  const response = await fetch(profileURL(site), {
    method: "PUT",
    credentials: "include",
    headers: profileHeaders(token),
    body: JSON.stringify({ state }),
  });
  if (!response.ok) throw new Error("Saved website state could not be updated.");
}

export async function deleteProfile(site: string, token: string): Promise<void> {
  const response = await fetch(profileURL(site), {
    method: "DELETE",
    credentials: "include",
    headers: profileHeaders(token),
  });
  if (!response.ok) throw new Error("Saved website state could not be removed.");
}
