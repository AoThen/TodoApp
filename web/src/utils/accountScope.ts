// The active account is tab-local. The verified server origin/path and user ID
// namespace storage shared by tabs on the same page origin.
let activeScope: string | null = null;
let revision = 0;
let verifiedUserId: string | null = null;

export function setAccountScope(scope: string | null, userId: string | null = null): void {
  activeScope = scope;
  verifiedUserId = userId;
  revision++;
}

export function getAccountRevision(): number {
  return revision;
}

export function accountStorageKey(key: string): string {
  return activeScope === null ? key : `${key}:${activeScope}`;
}

export function getVerifiedUserId(): string | null {
  return verifiedUserId;
}

export function tokenUserId(token: string): string | null {
  try {
    const payload = token.split('.')[1].replace(/-/g, '+').replace(/_/g, '/');
    const { sub } = JSON.parse(atob(payload));
    return typeof sub === 'string' ? sub : null;
  } catch {
    return null;
  }
}
