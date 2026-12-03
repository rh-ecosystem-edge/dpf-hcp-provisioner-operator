import { formatSince } from './format';

describe('formatSince', () => {
  it('formats hours relative to now', () => {
    expect(
      formatSince('2026-12-03T10:00:00Z', new Date('2026-12-03T12:00:00Z')),
    ).toBe('2 hours ago');
  });

  it('renders a dash for empty or invalid timestamps', () => {
    expect(formatSince('')).toBe('—');
    expect(formatSince('not-a-date')).toBe('—');
  });

  it('clamps future timestamps to just now', () => {
    expect(
      formatSince('2026-12-03T13:00:00Z', new Date('2026-12-03T12:00:00Z')),
    ).toBe('just now');
  });
});
