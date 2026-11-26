import { describe, expect, it } from 'vitest';
import {
  deriveWsUrl,
  deriveWsUrlFromScript,
  findEmbedScript,
  resolveConfig,
} from '../src/config';

function makeDoc(html: string): Document {
  document.documentElement.innerHTML = `<head></head><body>${html}</body>`;
  return document;
}

/** 用 URL 构造一个假的 Location 对象，避免依赖 jsdom 的 location。 */
function loc(href: string): Location {
  const u = new URL(href);
  return { protocol: u.protocol, host: u.host, href: u.href } as Location;
}

describe('deriveWsUrl', () => {
  it('uses wss for https pages', () => {
    expect(deriveWsUrl(loc('https://acme.com/app'))).toBe('wss://acme.com/ws');
  });

  it('uses ws for http pages', () => {
    expect(deriveWsUrl(loc('http://localhost:3000/'))).toBe('ws://localhost:3000/ws');
  });

  it('returns empty when location is absent', () => {
    expect(deriveWsUrl(undefined)).toBe('');
  });
});

describe('deriveWsUrlFromScript', () => {
  it('derives from the script origin, not the page origin', () => {
    expect(deriveWsUrlFromScript('https://ai-bridge.example.com/embed.js')).toBe(
      'wss://ai-bridge.example.com/ws',
    );
  });

  it('handles http', () => {
    expect(deriveWsUrlFromScript('http://localhost:8080/embed.js')).toBe('ws://localhost:8080/ws');
  });

  it('returns empty for invalid url', () => {
    expect(deriveWsUrlFromScript('not a url')).toBe('');
  });
});

describe('findEmbedScript', () => {
  it('finds the script by src pattern', () => {
    const doc = makeDoc('<script src="https://cdn.example.com/embed.js" data-site="acme"></script>');
    const el = findEmbedScript(doc);
    expect(el).not.toBeNull();
    expect(el?.dataset.site).toBe('acme');
  });

  it('matches embed.min.js', () => {
    const doc = makeDoc('<script src="https://cdn.example.com/embed.min.js"></script>');
    expect(findEmbedScript(doc)).not.toBeNull();
  });

  it('ignores unrelated scripts', () => {
    const doc = makeDoc('<script src="https://cdn.example.com/app.js"></script>');
    expect(findEmbedScript(doc)).toBeNull();
  });
});

describe('resolveConfig', () => {
  it('reads all data attributes', () => {
    const doc = makeDoc(`
      <script src="https://ai-bridge.example.com/embed.js"
        data-site="acme"
        data-token="tok-1"
        data-credential-type="cookie"
        data-position="bottom-left"
        data-title="下单助手"></script>
    `);
    const cfg = resolveConfig(doc, undefined);
    expect(cfg.site).toBe('acme');
    expect(cfg.token).toBe('tok-1');
    expect(cfg.credentialType).toBe('cookie');
    expect(cfg.position).toBe('bottom-left');
    expect(cfg.title).toBe('下单助手');
    expect(cfg.wsUrl).toBe('wss://ai-bridge.example.com/ws');
  });

  it('prefers data-ws-url when given', () => {
    const doc = makeDoc(`
      <script src="https://cdn.example.com/embed.js" data-site="acme"
        data-ws-url="wss://custom.example.com/ws"></script>
    `);
    expect(resolveConfig(doc, undefined).wsUrl).toBe('wss://custom.example.com/ws');
  });

  it('falls back to window.AiBridgeConfig', () => {
    const doc = makeDoc('');
    const win = {
      AiBridgeConfig: { site: 'from-window', token: 'wt', title: 'Win 助手' },
      location: loc('https://acme.com/'),
    } as unknown as Window & { AiBridgeConfig?: never };
    const cfg = resolveConfig(doc, win as never);
    expect(cfg.site).toBe('from-window');
    expect(cfg.token).toBe('wt');
    expect(cfg.title).toBe('Win 助手');
    expect(cfg.wsUrl).toBe('wss://acme.com/ws');
  });

  it('script attributes win over window config', () => {
    const doc = makeDoc('<script src="https://x.com/embed.js" data-site="from-script"></script>');
    const win = { AiBridgeConfig: { site: 'from-window' } } as never;
    expect(resolveConfig(doc, win).site).toBe('from-script');
  });

  it('parses custom headers from JSON', () => {
    const doc = makeDoc(
      `<script src="https://x.com/embed.js" data-headers='{"X-Tenant":"acme"}'></script>`,
    );
    expect(resolveConfig(doc, undefined).headers).toEqual({ 'X-Tenant': 'acme' });
  });

  it('ignores malformed headers JSON', () => {
    const doc = makeDoc(`<script src="https://x.com/embed.js" data-headers='{bad'></script>`);
    expect(resolveConfig(doc, undefined).headers).toBeUndefined();
  });

  it('autoMount defaults to true and can be disabled', () => {
    const on = makeDoc('<script src="https://x.com/embed.js"></script>');
    expect(resolveConfig(on, undefined).autoMount).toBe(true);

    const off = makeDoc('<script src="https://x.com/embed.js" data-auto-mount="false"></script>');
    expect(resolveConfig(off, undefined).autoMount).toBe(false);
  });

  it('defaults credentialType to bearer and position to bottom-right', () => {
    const doc = makeDoc('<script src="https://x.com/embed.js"></script>');
    const cfg = resolveConfig(doc, undefined);
    expect(cfg.credentialType).toBe('bearer');
    expect(cfg.position).toBe('bottom-right');
  });
});
