import { expect } from '@playwright/test';
import { runInNewContext } from 'node:vm';
import { test } from '../fixtures.mjs';

test('enables, tests and disables notifications on this browser', async ({ browser, fab, screens }) => {
  const page = await browser.newPage({ baseURL: fab });
  await page.addInitScript(() => {
    let subscription = null;
    window.pushManager = {
      getSubscription: async () => subscription,
      subscribe: async () => {
        const endpoint = 'https://web.push.apple.com/example';
        subscription = {
          endpoint,
          toJSON: () => ({ endpoint, keys: { auth: 'fixture', p256dh: 'fixture' } }),
          unsubscribe: async () => { subscription = null; return true; },
        };
        return subscription;
      },
    };
  });
  const requested = [];
  await page.route('**/v1/web-push**', route => {
    const request = route.request();
    if (request.method() === 'GET') return route.fulfill({ json: { publicKey: 'AQID' } });
    requested.push(new URL(request.url()).pathname);
    return route.fulfill({ status: 204 });
  });
  await page.goto('/settings');
  await page.getByRole('button', { name: 'Enable notifications' }).click();
  await expect(page.getByText('Notifications are on for this device.')).toBeVisible();
  await page.getByRole('button', { name: 'Send test notification' }).click();
  await expect(page.getByText('Push service accepted the test notification.')).toBeVisible();
  for (const colorScheme of ['light', 'dark']) {
    await page.emulateMedia({ colorScheme });
    await expect(page.locator('html')).toHaveAttribute('data-variant', colorScheme);
    await page.locator('fab-web-push').screenshot({ path: `${screens}/web-push-${colorScheme}.png`, animations: 'disabled' });
  }
  await page.getByRole('button', { name: 'Turn off notifications' }).click();
  await expect(page.getByRole('button', { name: 'Send test notification' })).toBeDisabled();
  expect(requested).toEqual(['/v1/web-push/subscribe', '/v1/web-push/test', '/v1/web-push/unsubscribe']);
});

test('the service worker badges notifications and opens their review screen', async ({ fab }) => {
  const manifest = await fetch(`${fab}/static/fab.webmanifest`);
  expect(manifest.headers.get('content-type')).toBe('application/manifest+json');
  const worker = await fetch(`${fab}/service-worker.js`);
  expect(worker.ok).toBeTruthy();
  const events = {};
  const displayed = [];
  const badges = [];
  const opened = [];
  const self = {
    location: { origin: fab },
    navigator: { setAppBadge: async n => badges.push(n) },
    registration: { showNotification: async (...args) => displayed.push(args) },
    clients: { matchAll: async () => [], openWindow: async path => opened.push(path) },
    addEventListener: (name, listener) => { events[name] = listener; },
  };
  runInNewContext(await worker.text(), { self, URL });
  const navigate = `${fab}/ws/atlas/work#answer-atlas/work:Q-1`;
  let pending;
  const waitUntil = work => { pending = work; };
  events.push({ data: { json: () => ({ notification: { title: 'Fab needs you', navigate, app_badge: '2' } }) }, waitUntil });
  await pending;
  expect(badges).toEqual([2]);
  expect(displayed).toHaveLength(1);
  events.notificationclick({ notification: { data: displayed[0][1].data, close() {} }, waitUntil });
  await pending;
  expect(opened).toEqual([navigate]);
});
