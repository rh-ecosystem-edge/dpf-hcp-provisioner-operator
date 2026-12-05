export function formatSince(since: string, now: Date = new Date()): string {
  if (!since) {
    return '—';
  }
  const then = new Date(since);
  if (Number.isNaN(then.getTime())) {
    return '—';
  }

  const diffMs = now.getTime() - then.getTime();
  if (diffMs <= 0) {
    return 'just now';
  }

  const minutes = Math.floor(diffMs / 60_000);
  if (minutes < 1) {
    return 'just now';
  }
  if (minutes < 60) {
    return `${minutes} minute${minutes === 1 ? '' : 's'} ago`;
  }

  const hours = Math.floor(minutes / 60);
  if (hours < 24) {
    return `${hours} hour${hours === 1 ? '' : 's'} ago`;
  }

  const days = Math.floor(hours / 24);
  return `${days} day${days === 1 ? '' : 's'} ago`;
}
