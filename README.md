# GitHub Actions Alarm

Shows how fast a personal GitHub account uses up its included GitHub Actions usage.

**Status: early probe.** It does not send any alarms yet. For now it finds out how quickly GitHub's
billing report picks up new usage. Warnings about the pace come next.

## What it does

- Polls GitHub's billing usage report and shows the usage of the month by repository and by day.
- Counts in US dollars like GitHub does, so a macOS minute weighs more than a Linux minute.
- Keeps usage of public repositories apart, because it is free. The report does not tell the two apart, so the app
  remembers for all usage whether the repository was public when it came in.
- Records every change in the report with the time it was seen.

## Run it

```sh
docker build -t github-actions-alarm .
docker run -p 127.0.0.1:8080:8080 -v actions-alarm:/data \
  -e GITHUB_USER=your-name -e GITHUB_BILLING_TOKEN=... github-actions-alarm
```

The page has no login and shows the names of private repositories. Keep it inside your own network.

| Variable | Default | Meaning |
| --- | --- | --- |
| `GITHUB_USER` | | Your GitHub account name |
| `GITHUB_BILLING_TOKEN` | | Token that may read the billing usage of the account. If a permission is missing, the page names it. |
| `INCLUDED_USD` | `12` | Included usage per month: 12 for GitHub Free, 18 for GitHub Pro |
| `COUNTED_USD` | | Corrects repositories that became public before the app was installed: `2026-12/my-repo=3.38` counts the first $3.38 of that month. Separate several with commas. |
| `POLL_INTERVAL` | `5m` | At least `1m` |
| `TZ` | `UTC` | Time zone of the displayed times |

`/api/state` returns the latest reports and all recorded changes as JSON. `/design` shows the design system.

The `deploy/` folder belongs to the author's own server.

## License

[MIT](LICENSE)
