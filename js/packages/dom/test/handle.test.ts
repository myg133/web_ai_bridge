import { beforeEach, describe, expect, it } from 'vitest';
import { HandleTable } from '../src/handle';
import { scanInteractive } from '../src/scanner';

describe('HandleTable', () => {
  beforeEach(() => {
    document.body.innerHTML = '';
  });

  it('assigns stable handles for the same scan', () => {
    document.body.innerHTML = `<button>a</button><button>b</button>`;
    const scanned = scanInteractive(document.body);
    const table = new HandleTable();
    const rev = table.refresh(scanned);

    expect(rev).toBe(1);
    expect(table.resolve('h1')).toBe(scanned[0]!.el);
    expect(table.resolve('h2')).toBe(scanned[1]!.el);
    expect(table.rev()).toBe(1);
  });

  it('increments rev on each refresh', () => {
    document.body.innerHTML = `<button>a</button>`;
    const table = new HandleTable();
    table.refresh(scanInteractive(document.body));
    table.refresh(scanInteractive(document.body));
    expect(table.rev()).toBe(2);
  });

  it('returns undefined for unknown handle', () => {
    const table = new HandleTable();
    expect(table.resolve('h99')).toBeUndefined();
  });

  it('detects a handle whose element left the DOM', () => {
    document.body.innerHTML = `<button id="x">x</button>`;
    const scanned = scanInteractive(document.body);
    const table = new HandleTable();
    table.refresh(scanned);

    document.getElementById('x')!.remove();
    expect(table.resolve('h1')).toBeUndefined();
  });

  it('keeps handle stable when element order is unchanged', () => {
    document.body.innerHTML = `<button id="a">A</button><button id="b">B</button>`;
    const table = new HandleTable();
    table.refresh(scanInteractive(document.body));
    const firstA = table.resolve('h1');
    table.refresh(scanInteractive(document.body));
    expect(table.resolve('h1')).toBe(firstA);
  });

  it('lists all handles', () => {
    document.body.innerHTML = `<button>a</button><input />`;
    const table = new HandleTable();
    table.refresh(scanInteractive(document.body));
    expect(table.handles().sort()).toEqual(['h1', 'h2']);
  });
});
