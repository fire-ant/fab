# Run the host factory

Fab keeps one private SQLite ledger and one Dagger session per workstream. The chief can review incoming TASK notes in **Notes** or with its ready-work tool. Start work from Fab after choosing a trusted repository and reviewing the brief. Starting a workstream, answering a decision, and approving AWS activity remain owner actions.

## Connect Codex subscriptions

Use Dagger v1.0.0 and its Codex subscription OAuth. Start `dagger agent`, run `/setup`, and choose **OpenAI Codex (ChatGPT subscription)**. Complete sign-in with the desired account. Keep the files outside the checkout with mode `0600`.

```sh
install -d -m 700 "$HOME/.config/fab/dagger"
DAGGER_CONFIG="$HOME/.config/fab/dagger/default.toml" dagger agent
DAGGER_CONFIG="$HOME/.config/fab/dagger/team-a.toml" dagger agent
DAGGER_CONFIG="$HOME/.config/fab/dagger/team-b.toml" dagger agent
```

Run Fab's control session with the default Dagger config. Use `--host-config` to map workstream paths to additional configs. A holder picks the most specific prefix when it starts. For example, `engineering/project/import` uses the route for `engineering/project` if both `engineering` and `engineering/project` are configured. A model stage uses providers configured in that holder's account file. Copy any relevant Dagger settings by running the documented `dagger settings --global` command with each account's `DAGGER_CONFIG`, especially for GitHub and optional AWS tools. Keep provider settings out of the Fab checkout's `.env` when using scoped accounts. Release an existing holder through Fab before changing its account assignment.

```toml
[subscriptions]
"team-a" = "/absolute/path/to/team-a.toml"
"team-b" = "/absolute/path/to/team-b.toml"
```

All workstream stages inherit the holder's credentials. The chief uses the control session's login by default. For a Codex-only setup, keep Codex as the sole enabled provider in these configs. Fab's account selection does not balance quotas across accounts.

## Give a workstream an AWS role

Put Identity Center settings in an `[sso-session NAME]` section with `sso_start_url`, `sso_region`, and `sso_registration_scopes = sso:account:access`. The role profile references it with `sso_session` and sets `sso_account_id`, `sso_role_name`, and workload `region`. Sign in with the host CLI. For a remote host, add `--use-device-code` to the login command.

```sh
aws sso login --profile BUILD_PROFILE
aws sts get-caller-identity --profile BUILD_PROFILE
dagger settings --global --env aws aws credentials 'cmd://fab aws-credential-file BUILD_PROFILE'
dagger settings --global --env aws aws ssoProfile BUILD_PROFILE
dagger settings --global --env aws aws region us-east-1
dagger api call --env aws aws run --service sts --operation get-caller-identity
```

Only temporary IAM role credentials enter the AWS CLI container as a Dagger secret. The host keeps its SSO config and login cache. Each call prompts for approval with the profile, region and exact arguments. The AWS CLI output becomes visible to the caller and its Dagger trace, so keep secrets out of request arguments and results. If SSO expires, sign in again and retry the operation deliberately.

To make the tool available in a trusted workstream, install the fork's `aws` module at a pinned revision in a named environment in the **target** repository. Configure the secret, profile and region for that environment on the host, and set Fab's `[environments].build` to the same name. Keep the AWS module out of unrelated environments. Run operations under a role with permissions appropriate to that workstream.

## Intake from a local Slack bridge

Start Fab with `--slack-socket "$FAB_HOME/slack.sock"`. The socket serves only the Slack intake endpoint and is accessible through the owner's filesystem. An authorized local bridge can forward a DM from the owner or a message mentioning the owner. The bridge filters for the intended workspace and Slack identity. Fab accepts one event per POST and records it once, even after restarting. Imported messages are quoted in private notes under `inbox/slack`.

```sh
curl --unix-socket "$FAB_HOME/slack.sock" \
  -H 'Content-Type: application/json' \
  -d '{"id":"example-dm-1","kind":"owner_dm","text":"Review the deployment plan"}' \
  http://localhost/v1/slack/events
```

Use a stable event ID and either `owner_dm` or `owner_mention`. An optional `url` may link to the message on `app.slack.com`. HTTP 204 means Fab has saved the event or recognized a retry. Retry transport failures and HTTP 5xx with the same ID. Fab requires a separate authorized event publisher. Slack desktop does not expose this interface.

## Intake from Linear

Use a read-only Linear personal API key. Add it to the private `--host-config` file, with mode `0600`. Fab uses the go-linear v2 SDK to poll once a minute. It imports Todo and In Progress issues assigned to the authenticated viewer. If you configure team keys and a label, it also imports issues in those teams with that label.

```toml
[linear]
api_key = "lin_api_..."
teams = ["TEAM"]
label = "Factory Ready"
backlog_teams = ["TEAM"]
```

Leave `teams` and `label` out for personal intake only. Imports are snapshots under `inbox/linear` keyed by issue UUID. Follow the source link for current scope before starting. Changes in Linear never overwrite Fab notes, recreate dismissed items, or start work automatically.

Open **Linear** in Fab to filter issues and linked workstreams by initiative, project, and team. Set `backlog_teams` to show all backlog statuses for those teams, including unassigned issues. Choose **Unassigned backlog** in **Issue view** or ask the chief to review that team's backlog. Backlog review creates no TASKs. **Start…** opens Fab's composer for eligible intake so you can review the brief and select a repository. Linked issues remain visible after they leave intake, as long as the API key can still read them.

## Open Fab from a phone

Keep Fab's main listener on loopback. Run Tailscale Serve against the **separate** Fab Tailnet listener. Use your exact Tailscale login and the full HTTPS host including the port when it is not 443.

```sh
DAGGER_CONFIG="$HOME/.config/fab/dagger/default.toml" \
dagger api with-session fab serve --workspace . --host-config "$HOME/.config/fab/host.toml" \
  --slack-socket "$FAB_HOME/slack.sock" --tailnet-listen 127.0.0.1:7071 \
  --tailnet-host machine.example.ts.net:8444 --tailnet-login owner@example.com \
  --tailnet-device 100.64.0.42 --tailnet-device fd7a:115c:a1e0::42

tailscale serve --bg --https=8444 http://127.0.0.1:7071
```

On the laptop, open **Settings → Phone access** and scan the QR code with Tailscale active on the phone. Set `--tailnet-device` to the phone's Tailscale IPv4 and IPv6 addresses to restrict remote access to that device. Include the laptop's Tailscale addresses if you also want to open the Serve URL from the laptop itself. With no device addresses configured, the remote listener allows devices signed in as the configured owner. Use HTTP Serve so it forwards the verified identity and peer address. The main listener remains available to local CLI clients and Dagger callbacks.

For Web Push on an iPhone, open the Tailnet URL in Safari, add Fab to the Home Screen with **Open as Web App**, and launch it from the icon. In **Settings → Notifications**, tap **Enable notifications**, accept the iOS permission, then tap **Send test notification**. New questions and approval prompts send a private count, and tapping an alert opens the relevant workstream, conversation, or **Needs you** in Fab. The badge updates when push arrives or when Fab is open. Enable Tailscale to use the links and controls.

For phone push through ntfy, subscribe to a private topic on the phone and give Fab a publish token. Add this to the same private configuration file.

```toml
[push]
server = "https://your-ntfy-server.example"
topic = "fab-alerts"
token = "tk_..."
fab_url = "https://machine.example.ts.net:8444/"
```

Fab sends a count and a dashboard link when new decisions are waiting. Delivery is remembered in the ledger after ntfy acknowledges it. An interrupted delivery may be sent again. With no push configuration, use Fab's **Needs you** view.

## Verify and operate

Run `fab probe --factory` to verify the checkout, Dagger and GitHub wiring without a model turn. Before routing real work, run one harmless turn per subscription profile and confirm it used the intended model and account. Test AWS with caller identity only. Test Linear and Slack against an issue or message deliberately created for intake, then inspect the ready queue.

On macOS, use a LaunchAgent under the signed-in user and point it at the pinned Dagger executable, Fab checkout, and private configuration. Start the service after Docker is available. Review the service log for session, intake, and push errors. Restart Fab after editing host config. Workstream holders survive a normal Fab restart.
