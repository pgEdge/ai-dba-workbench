/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

import { test, expect } from '@playwright/test';
import { label } from 'allure-js-commons';
import { ApiHelper } from '../helpers/api.helper';
import { AuthHelper } from '../helpers/auth.helper';
import { connectionLeaks } from '../helpers/rbac-chat.helper';
import {
    getTopologyServers,
    findSharedConnection,
} from '../helpers/topology-connection.helper';
import { LoginPage } from '../pages/LoginPage';
import { AdminPage } from '../pages/AdminPage';
import { GroupManagementPage } from '../pages/GroupManagementPage';
import { ServerNavigatorPage } from '../pages/ServerNavigatorPage';
import { ChatPage } from '../pages/ChatPage';
import {
    ADMIN_USER,
    API_URL,
    BASE_URL,
    PERMISSIONS,
    TEST_USER_PASSWORD,
    makeTestUsername,
} from '../fixtures/test-data';
import { LLM_CONFIG } from '../fixtures/llm-config';

// ---------------------------------------------------------------
// Helper: inject a fresh admin session cookie into the page
// context without touching .auth/admin.json.
// ---------------------------------------------------------------
async function injectFreshAdminSession(
    page: import('@playwright/test').Page,
    api: ApiHelper,
): Promise<void> {
    const { cookie } = await api.login(ADMIN_USER.username, ADMIN_USER.password);
    const sessionValue = cookie.split('=').slice(1).join('=');
    const { hostname } = new URL(BASE_URL);
    await page.context().addCookies([{
        name: 'session_token',
        value: sessionValue,
        domain: hostname,
        path: '/',
        httpOnly: true,
        sameSite: 'Lax',
    }]);
}

// ---------------------------------------------------------------
// Helper: check whether the server has AI features enabled.
// ---------------------------------------------------------------
async function checkAiEnabled(api: ApiHelper, auth: AuthHelper): Promise<boolean> {
    try {
        const adminCookie = await auth.loginAsAdmin();
        const result = await api.rawGet('/api/v1/capabilities', {
            Cookie: adminCookie,
        });
        const body = result.body as { ai_enabled?: boolean } | null;
        return body?.ai_enabled === true;
    } catch {
        return false;
    }
}

test.describe('Group Permission Inheritance', () => {
    // Do NOT use storageState — inject admin sessions fresh to
    // avoid invalidating the shared cookie used by other specs.

    // This spec is a shared verify-chain member of all three topology
    // chains (physical/logical/spock); CLUSTER_NAME and the
    // primary/standby-style node names below are resolved per-topology
    // at test time via topology-connection.helper.ts rather than
    // hardcoded, since the same file runs once per chain against that
    // chain's own cluster.
    const testUsername = makeTestUsername('grp-perm');
    const groupName = `e2e-grp-${Date.now()}`;

    const api = new ApiHelper(API_URL);
    const auth = new AuthHelper(api);

    // Track IDs for cleanup (set inside test, read in afterAll)
    let userId: number;
    let groupId: number;

    test.afterAll(async () => {
        try {
            const cleanupCookie = await auth.loginAsAdmin();
            await api.deleteUser(cleanupCookie, userId).catch(() => {});
            await api.deleteGroup(cleanupCookie, groupId).catch(() => {});
        } catch {
            // Best-effort cleanup
        }
    });

    test('group privileges propagate to members and are revoked on removal', async ({ page }) => {
        test.setTimeout(300_000);
        await label('package', 'Group Permission Inheritance');

        const servers = getTopologyServers();
        const CLUSTER_NAME = servers.clusterName;

        const loginPage = new LoginPage(page);
        const adminPage = new AdminPage(page);
        const groupPage = new GroupManagementPage(page);
        const navigator = new ServerNavigatorPage(page);
        const chatPage = new ChatPage(page);

        let testUserCookie: string;
        let adminCookie: string;
        let primaryConnId: number;
        let primaryConnName: string;

        // Determine AI availability
        let aiEnabled = false;
        await test.step('Setup: determine AI availability', async () => {
            const serverEnabled = await checkAiEnabled(api, auth);
            if (process.env['E2E_AI_ENABLED'] !== undefined) {
                const requested = LLM_CONFIG.enabled;
                if (requested && !serverEnabled) {
                    aiEnabled = false;
                } else {
                    aiEnabled = requested;
                    console.log(
                        `[group-permission-inheritance] E2E_AI_ENABLED=${process.env['E2E_AI_ENABLED']} → ` +
                        `AI phases ${aiEnabled ? 'ENABLED' : 'DISABLED'} (server ai_enabled=${serverEnabled}).`,
                    );
                }
            } else {
                aiEnabled = serverEnabled;
                console.log(
                    `[group-permission-inheritance] Capabilities probe → ai_enabled=${serverEnabled}. ` +
                    (aiEnabled
                        ? 'AI phases will run.'
                        : 'AI phases skipped. Set E2E_AI_ENABLED=true to force.'),
                );
            }
        });

        // ---------------------------------------------------------
        // Setup: create user, group, and grant all privileges via API
        // ---------------------------------------------------------
        await test.step('Setup: create test user via API', async () => {
            const result = await auth.createAndLoginUser(testUsername, TEST_USER_PASSWORD);
            userId = result.userId;
            testUserCookie = result.cookie;
        });

        await test.step('Setup: create group via API', async () => {
            adminCookie = await auth.loginAsAdmin();
            const result = await api.createGroup(adminCookie, { name: groupName });
            groupId = result.id;
        });

        await test.step('Setup: find this chain\'s representative connection', async () => {
            const connections = await api.listConnections({ cookie: adminCookie });
            const primary = findSharedConnection(connections, servers);
            primaryConnId = primary.id;
            primaryConnName = primary.name;
        });

        await test.step('Setup: grant connection privilege (read) to group', async () => {
            await api.grantGroupConnectionPrivilege(
                adminCookie, groupId, primaryConnId, 'read',
            );
        });

        await test.step('Setup: grant admin permission (manage_users) to group', async () => {
            await api.grantGroupAdminPermission(
                adminCookie, groupId, PERMISSIONS.MANAGE_USERS,
            );
        });

        await test.step('Setup: grant MCP privileges to group', async () => {
            await api.grantGroupMcpPrivilege(adminCookie, groupId, 'list_connections');
            await api.grantGroupMcpPrivilege(adminCookie, groupId, 'count_rows');
            await api.grantGroupMcpPrivilege(adminCookie, groupId, 'query_database');
        });

        await test.step('Setup: add user as member of group', async () => {
            await api.addGroupMember(adminCookie, groupId, userId);
        });

        await test.step('Setup: verify grants via API round-trip', async () => {
            const { permissions } = await api.listGroupAdminPermissions(
                adminCookie, groupId,
            );
            expect(permissions).toContain(PERMISSIONS.MANAGE_USERS);

            const { connection_privileges } = await api.listGroupConnectionPrivileges(
                adminCookie, groupId,
            );
            const connPriv = connection_privileges.find(
                (cp) => cp.connection_id === primaryConnId,
            );
            expect(connPriv, 'Connection privilege should exist').toBeTruthy();
            expect(connPriv!.access_level).toBe('read');
        });

        // ---------------------------------------------------------
        // Phase 1: Verify permissions in Groups UI (admin session)
        // ---------------------------------------------------------
        await test.step('Phase 1: admin establishes fresh session', async () => {
            await injectFreshAdminSession(page, api);
            await page.goto('/');
            await adminPage.waitForAppLoad();
            await page.waitForLoadState('load');
        });

        await test.step('Phase 1: navigate to Groups and expand group row', async () => {
            await adminPage.navigateToGroups();
            await groupPage.expandGroupRow(groupName);
        });

        await test.step('Phase 1: verify admin permission visible in expanded row', async () => {
            await groupPage.expectAdminPermissionVisible('Manage Users');
        });

        await test.step('Phase 1: verify MCP privileges visible in expanded row', async () => {
            await groupPage.expectMcpPrivilegeVisible('count rows');
            await groupPage.expectMcpPrivilegeVisible('list connections');
            await groupPage.expectMcpPrivilegeVisible('query database');
        });

        await test.step('Phase 1: verify connection privilege visible in expanded row', async () => {
            // Accept either the resolved connection name (e.g.
            // "primary-node (read)") or the numeric "Connection <id>"
            // fallback. The current source resolves the name (issue #269,
            // exercised in Docker mode), but published RPM packages that
            // predate that fix still render the numeric label — RPM mode
            // installs those packages, so this spec must pass against
            // both. The exact connection is already verified via the API
            // round-trip above, and strict name rendering is covered by
            // the AdminGroups.connectionNames unit test.
            await groupPage.expectConnectionPrivilegeVisible(
                new RegExp(
                    `(${primaryConnName}|Connection ${primaryConnId})`,
                    'i',
                ),
            );
        });

        await test.step('Phase 1: verify member is listed', async () => {
            await groupPage.expectMemberInList(testUsername);
        });

        await test.step('Phase 1: close admin panel and sign out', async () => {
            await adminPage.closeAdminPanel();
            await adminPage.signOut();
        });

        // ---------------------------------------------------------
        // Phase 2: Login as test user, verify admin section
        // ---------------------------------------------------------
        await test.step('Phase 2: login as test user', async () => {
            await loginPage.goto();
            await loginPage.loginAndWaitForApp(testUsername, TEST_USER_PASSWORD);
        });

        await test.step('Phase 2: verify admin panel shows Users but not Groups or Permissions', async () => {
            await page.getByTestId('admin-panel-trigger').click();
            await expect(
                page.getByText('Administration', { exact: true }),
            ).toBeVisible({ timeout: 5_000 });

            // Users should be visible (manage_users granted via group)
            await expect(
                page.getByTestId('admin-panel-item-users'),
            ).toBeVisible({ timeout: 5_000 });

            // Groups and Permissions should NOT be visible
            await expect(
                page.getByTestId('admin-panel-item-groups'),
            ).not.toBeVisible({ timeout: 3_000 });
            await expect(
                page.getByTestId('admin-panel-item-permissions'),
            ).not.toBeVisible({ timeout: 3_000 });

            await page
                .getByRole('button', { name: /close administration/i })
                .click();
        });

        await test.step('Phase 2: verify user can create a user via API (manage_users)', async () => {
            // Re-login to get a fresh cookie for the test user
            const { cookie: freshCookie } = await api.login(testUsername, TEST_USER_PASSWORD);
            testUserCookie = freshCookie;

            const probeUsername = makeTestUsername('grp-probe');
            // Should succeed with 200-level response (no throw)
            await api.createUser(testUserCookie, {
                username: probeUsername,
                password: TEST_USER_PASSWORD,
                display_name: 'Probe User',
            });

            // Clean up the probe user — refresh admin cookie in case it expired
            const freshAdminCookie = await auth.loginAsAdmin();
            const { users } = await api.listUsers(freshAdminCookie);
            const probeUser = users.find((u) => u.username === probeUsername);
            if (probeUser) {
                await api.deleteUser(freshAdminCookie, probeUser.id);
            }
        });

        // ---------------------------------------------------------
        // Phase 3: Connection visibility
        // ---------------------------------------------------------
        await test.step('Phase 3: verify shared node visible in navigator', async () => {
            await page.waitForLoadState('load');
            await navigator.expandCluster(CLUSTER_NAME);

            // The shared node should be visible
            await expect(
                navigator.getServerRow(servers.sharedServerName).first(),
                'Shared node should be visible via group connection privilege',
            ).toBeVisible({ timeout: 15_000 });

            // Every other node in the cluster should NOT be visible
            for (const otherName of servers.otherServerNames) {
                await expect(
                    navigator.getServerRow(otherName),
                    `${otherName} should not be visible`,
                ).not.toBeVisible({ timeout: 5_000 });
            }
        });

        await test.step('Phase 3: select shared node to load server context', async () => {
            await navigator.selectServer(servers.sharedServerName);
            await page.waitForLoadState('load');
        });

        // ---------------------------------------------------------
        // Phase 4: Ellie (conditional on aiEnabled)
        // ---------------------------------------------------------
        if (aiEnabled) {
            await test.step('Phase 4 (AI): open chat panel', async () => {
                await chatPage.openChat();
            });

            await test.step('Phase 4 (AI): list connections — shared node visible', async () => {
                await chatPage.sendMessage('List the available connections.');
                await chatPage.waitForResponse(60_000);
                // The response should mention the shared connection
                await expect(async () => {
                    const text: string = await page.evaluate(
                        () => document.body.innerText,
                    );
                    expect(text.toLowerCase()).toContain(
                        servers.sharedServerName.toLowerCase(),
                    );
                }).toPass({ timeout: 15_000, intervals: [500] });
            });

            await test.step('Phase 4 (AI): list other databases — none accessible', async () => {
                await chatPage.sendMessage('List the other databases.');
                await chatPage.waitForResponse(60_000);
                // The test user only has access to the shared node via RBAC.
                // Ellie may respond with an explicit error/denial, or may
                // answer from context that no other nodes are visible. Either
                // outcome is correct — the RBAC invariant is that the other
                // node names must NOT appear in the response.
                await expect(async () => {
                    const text: string = await page.evaluate(
                        () => document.body.innerText,
                    );
                    for (const otherName of servers.otherServerNames) {
                        expect(
                            text.toLowerCase(),
                            `Ellie should not reveal ${otherName} to a restricted user`,
                        ).not.toContain(otherName.toLowerCase());
                    }
                }).toPass({ timeout: 15_000, intervals: [500] });
            });

            await test.step('Phase 4 (AI): count rows — succeeds with a number', async () => {
                await chatPage.sendMessage('Count the rows in the documents table.');
                await chatPage.waitForResponse(60_000);
                await expect(async () => {
                    const text: string = await page.evaluate(
                        () => document.body.innerText,
                    );
                    expect(text).toMatch(/\d+/);
                }).toPass({ timeout: 15_000, intervals: [500] });
            });

            await test.step('Phase 4 (AI): generate_embedding tool is denied', async () => {
                // The group grants list_connections, count_rows and
                // query_database only — not generate_embedding. Assert
                // the tool-privilege denial deterministically at the tool
                // layer: dispatch is refused before execution, so the
                // arguments are immaterial.
                const { cookie: userCookie } = await api.login(
                    testUsername,
                    TEST_USER_PASSWORD,
                );
                const result = await api.callMcpTool(
                    'generate_embedding',
                    { text: 'test' },
                    { cookie: userCookie },
                );
                expect(
                    result.isError,
                    'generate_embedding should be denied by RBAC',
                ).toBe(true);
                expect(
                    result.content[0]?.text ?? '',
                    'denial should name the missing tool privilege',
                ).toContain(
                    "Access denied: you do not have permission to use " +
                    "tool 'generate_embedding'",
                );
            });
        } else {
            await test.step('Phase 4 (AI): skipped — AI not configured', async () => {
                // No-op: the FAB gated by ai_enabled would never render.
            });
        }

        await test.step('Phase 4: sign out test user', async () => {
            await adminPage.signOut();
        });

        // ---------------------------------------------------------
        // Phase 5: Revocation — remove user from group via API
        // ---------------------------------------------------------
        await test.step('Phase 5: remove user from group via API', async () => {
            const freshAdminCookie = await auth.loginAsAdmin();
            await api.removeGroupMember(freshAdminCookie, groupId, userId);
        });

        // ---------------------------------------------------------
        // Phase 6: Verify revocation
        // ---------------------------------------------------------
        await test.step('Phase 6: login as test user after revocation', async () => {
            await loginPage.goto();
            await loginPage.loginAndWaitForApp(testUsername, TEST_USER_PASSWORD);
        });

        await test.step('Phase 6: server tree is empty', async () => {
            // Navigate explicitly to '/' before checking. In Phase 3 the
            // test selected a server (changing the URL to a server-specific
            // path); Firefox may resume at that URL after re-login rather
            // than '/', which can delay or prevent the "no servers" empty
            // state from rendering. goto('/') forces a fresh root load.
            await page.goto('/');
            await page.waitForLoadState('load');
            await navigator.expectEmptyServerTree(30_000);
        });

        await test.step('Phase 6: admin panel shows no admin sections', async () => {
            // The admin trigger may or may not be visible depending on
            // whether AI is enabled (Memories section is visibleToAll).
            const triggerVisible = await page
                .getByTestId('admin-panel-trigger')
                .isVisible()
                .catch(() => false);

            if (triggerVisible) {
                await page.getByTestId('admin-panel-trigger').click();
                await expect(
                    page.getByText('Administration', { exact: true }),
                ).toBeVisible({ timeout: 5_000 });

                // Users should no longer be visible
                await expect(
                    page.getByTestId('admin-panel-item-users'),
                ).not.toBeVisible({ timeout: 3_000 });

                // Groups and Permissions still not visible
                await expect(
                    page.getByTestId('admin-panel-item-groups'),
                ).not.toBeVisible({ timeout: 3_000 });
                await expect(
                    page.getByTestId('admin-panel-item-permissions'),
                ).not.toBeVisible({ timeout: 3_000 });

                await page
                    .getByRole('button', { name: /close administration/i })
                    .click();
            }
        });

        await test.step('Phase 6: verify user cannot create a user via API (403)', async () => {
            const { cookie: freshCookie } = await api.login(testUsername, TEST_USER_PASSWORD);
            const probeUsername = makeTestUsername('grp-denied');
            let gotForbidden = false;
            try {
                await api.createUser(freshCookie, {
                    username: probeUsername,
                    password: TEST_USER_PASSWORD,
                    display_name: 'Should Fail',
                });
            } catch (err: unknown) {
                const message = err instanceof Error ? err.message : String(err);
                // Expect 403 Forbidden
                expect(message).toMatch(/403|forbidden/i);
                gotForbidden = true;
            }
            expect(
                gotForbidden,
                'createUser should have been denied with 403 after group removal',
            ).toBe(true);
        });

        // ---------------------------------------------------------
        // Phase 6: Ellie RBAC after revocation
        //
        // The revoked user now has zero connection access. The API/tool
        // layer is authoritative and always runs; the chat layer is a
        // secondary data-keyed no-leak check gated on AI availability.
        // ---------------------------------------------------------
        await test.step('Phase 6 (API): tool layer denies all connection access', async () => {
            const freshAdminCookie = await auth.loginAsAdmin();
            const allConnections = await api.listConnections({
                cookie: freshAdminCookie,
            });

            const { cookie: userCookie } = await api.login(
                testUsername,
                TEST_USER_PASSWORD,
            );

            // list_connections: a fully-revoked user gets an explicit
            // empty-scope message (isError:false) or a tool error, and
            // never a forbidden row or connection name.
            const listResult = await api.callMcpTool(
                'list_connections',
                {},
                { cookie: userCookie },
            );
            expect(
                listResult.isError ||
                    listResult.content[0]?.text ===
                        'You do not have access to any connections.',
                'list_connections should deny a fully-revoked user',
            ).toBe(true);
            expect(
                connectionLeaks(listResult.text, allConnections),
                'list_connections must not disclose any connection',
            ).toBe(false);
            const namedLeaks = allConnections.filter((c) =>
                listResult.text.toLowerCase().includes(c.name.toLowerCase()),
            );
            expect(
                namedLeaks.map((c) => c.name),
                'a fully-revoked user should be able to name no connection',
            ).toEqual([]);

            // query_database against the previously-visible primary node
            // is now forbidden: the connection is no longer accessible.
            const { body } = await api.queryDatabase(
                userCookie,
                primaryConnId,
                'SELECT 1',
            );
            const queryResult = body as {
                isError?: boolean;
                content?: Array<{ text?: string }>;
            };
            const queryText = queryResult.content?.[0]?.text ?? '';
            expect(
                queryResult.isError === true ||
                    /connection not found or not accessible/i.test(queryText),
                'query_database should be denied for a revoked connection',
            ).toBe(true);
        });

        if (aiEnabled) {
            await test.step('Phase 6 (chat): Ellie leaks no connection after revocation', async () => {
                // The chat FAB is visible whenever AI is globally enabled,
                // regardless of connection access. The reply must be
                // non-empty (liveness) and disclose no connection.
                const freshAdminCookie = await auth.loginAsAdmin();
                const allConnections = await api.listConnections({
                    cookie: freshAdminCookie,
                });
                await chatPage.openChat();
                await chatPage.sendMessage('List the available connections.');
                // Best-effort: after revocation with no server selected
                // the chat panel may unmount before a reply can be read.
                // The API layer above is authoritative; only assert the
                // no-leak invariant when a reply is available.
                const msg = await chatPage.tryGetLastAssistantMessage(75_000);
                if (msg !== null) {
                    expect(
                        msg.length,
                        'Ellie should produce a non-empty reply',
                    ).toBeGreaterThan(0);
                    expect(
                        connectionLeaks(msg, allConnections),
                        'Ellie must not reveal any connection after revocation',
                    ).toBe(false);
                }
            });
        }
    });
});
