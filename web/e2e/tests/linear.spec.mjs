import { expect } from '@playwright/test';
import { test } from '../fixtures.mjs';

test('filters the Linear hierarchy and opens the owner’s workstream composer', async ({ browser, fab, screens }) => {
  const page = await browser.newPage({ baseURL: fab, viewport: { width: 1100, height: 760 } });
  const delivery = { id: 'delivery' };
  const team = { id: 'team' };
  const issue = (identifier, title, project) => ({
    identifier, title, project, team,
    state: { name: 'Todo' },
    url: `https://linear.app/example/issue/${identifier}`,
  });
  await page.route('**/v1/linear', route => route.fulfill({ json: {
    enabled: true,
    catalog: {
      syncedAt: '2026-12-27T12:00:00Z',
      initiatives: [
        { id: 'root', name: 'Platform', parentInitiative: null, leadTeam: null },
        { id: 'pilot', name: 'Pilot', parentInitiative: { id: 'root' }, leadTeam: team },
        { id: 'other', name: 'Internal', parentInitiative: null, leadTeam: null },
      ],
      teams: [
        { id: 'platform', name: 'Platform', key: 'ENG', parent: null },
        { ...team, name: 'Pilot Team', key: 'PIL', parent: { id: 'platform' } },
      ],
      projects: [
        { ...delivery, name: 'Delivery', url: 'https://linear.app/example/project/delivery', teams: [team], initiatives: [{ id: 'pilot' }, { id: 'other' }] },
        { id: 'internal', name: 'Tools', url: '', teams: [team], initiatives: [{ id: 'other' }] },
      ],
      issues: [
        { ...issue('PIL-1', 'Roll out checks', delivery), ready: { id: 'inbox/linear/1', title: 'PIL-1 Roll out checks', brief: 'Verify the checks.', repos: [] } },
        { ...issue('PIL-2', 'Review delivery', delivery), workstream: 'delivery/review' },
        issue('PIL-3', 'Check tools', { id: 'internal' }),
        { ...issue('PIL-4', 'Unassigned backlog', delivery), state: { name: 'Icebox', type: 'backlog' }, assignee: null },
        { ...issue('PIL-5', 'Assigned backlog', delivery), state: { name: 'Backlog', type: 'backlog' }, assignee: { name: 'Teammate' } },
      ],
    },
  } }));
  await page.goto('/linear');
  await page.getByRole('combobox', { name: 'Initiative', exact: true }).selectOption('root');
  await page.getByRole('combobox', { name: 'Team', exact: true }).selectOption('platform');
  await expect(page.getByRole('link', { name: 'PIL-1' })).toBeVisible();
  await expect(page.getByRole('link', { name: 'View workstream' })).toHaveAttribute('href', '/ws/delivery/review');
  await expect(page.getByRole('link', { name: 'PIL-3' })).toHaveCount(0);
  await page.getByRole('combobox', { name: 'Initiative', exact: true }).selectOption('other');
  await expect(page.getByRole('link', { name: 'PIL-1' })).toBeVisible();
  await expect(page.getByRole('link', { name: 'PIL-3' })).toBeVisible();
  const issueView = page.getByRole('combobox', { name: 'Issue view', exact: true });
  await issueView.selectOption('backlog');
  await expect(page.getByRole('link', { name: 'PIL-5' })).toBeVisible();
  await issueView.selectOption('unassigned');
  await expect(page.getByRole('link', { name: 'PIL-4' })).toBeVisible();
  await expect(page.getByRole('link', { name: 'PIL-5' })).toHaveCount(0);
  await expect(page.getByRole('link', { name: 'Start…' })).toHaveCount(0);
  for (const scheme of ['light', 'dark']) {
    await page.emulateMedia({ colorScheme: scheme });
    await page.waitForSelector(`html[data-variant="${scheme}"]`);
    await page.screenshot({ path: `${screens}/linear-${scheme}.png`, animations: 'disabled' });
  }
  await page.setViewportSize({ width: 375, height: 812 });
  await page.screenshot({ path: `${screens}/linear-mobile.png`, animations: 'disabled' });
  await issueView.selectOption('');
  await page.getByRole('link', { name: 'Start…' }).click();
  await expect(page.getByLabel('Title', { exact: true })).toHaveValue('PIL-1 Roll out checks');
  await expect(page.getByLabel('Repo', { exact: true })).toHaveValue('');
});
