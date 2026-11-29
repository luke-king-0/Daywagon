import { afterEach, describe, expect, it, vi } from 'vitest';
import { captureSource, getSource, resetSource } from './source';

function visit(search: string, referrer = '') {
  window.history.replaceState(null, '', `/${search}`);
  Object.defineProperty(document, 'referrer', {
    value: referrer,
    configurable: true,
  });
}

afterEach(() => {
  resetSource();
  vi.unstubAllGlobals();
  sessionStorage.clear();
  visit('');
});

describe('source capture', () => {
  it('reads the utm values and the referrer host', () => {
    visit(
      '?utm_source=fb&utm_medium=social&utm_campaign=spring',
      'https://www.facebook.com/groups/x?y=1',
    );
    expect(getSource()).toEqual({
      utmSource: 'fb',
      utmMedium: 'social',
      utmCampaign: 'spring',
      referrer: 'www.facebook.com',
    });
  });

  it('ignores empty values and our own host', () => {
    visit('?utm_source=&utm_medium=%20', `${window.location.origin}/page`);
    expect(getSource()).toBeUndefined();
  });

  it('keeps the first touch for the session', () => {
    visit('?utm_source=first');
    captureSource();
    resetSource();
    visit('?utm_source=second', 'https://other.example/');
    expect(getSource()).toEqual({ utmSource: 'first' });
  });

  it('keeps a direct first touch too', () => {
    visit('');
    captureSource();
    resetSource();
    visit('?utm_source=late');
    expect(getSource()).toBeUndefined();
  });

  it('works when storage throws', () => {
    const boom = () => {
      throw new Error('blocked');
    };
    vi.stubGlobal('sessionStorage', { getItem: boom, setItem: boom });
    visit('?utm_source=fb');
    expect(() => captureSource()).not.toThrow();
    expect(getSource()).toEqual({ utmSource: 'fb' });
    visit('?utm_source=later');
    expect(getSource()).toEqual({ utmSource: 'fb' });
  });
});
