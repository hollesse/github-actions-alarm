# GitHub Actions Alarm

Shows how fast a personal GitHub account uses up its included GitHub Actions usage.

It warns you through [Pushover](https://pushover.net) before private repositories stop building:

- **Rush (emergency):** at the speed of the last 6 hours the included usage would be gone within a day.
  Pushover repeats this message every 5 minutes, for an hour at most, until you acknowledge it. If at most a day of
  the month would be left by then, it is a normal message.
- **Pace:** at the current pace the included usage does not last until the end of the month.
- **Outlier:** all repositories together use unusually much on one day. The threshold
  drops when little is left for the rest of the month. The message names the biggest repositories and what is left.
- **Level:** 50, 75, 90 or 100 % are used.
- **Silence:** GitHub's report could not be read for 6 hours, for example because the token expired.

## What it does

- Polls GitHub's billing usage report and shows the usage of the month by repository and by day.
- Draws how the usage adds up over the month, next to the limit and the current pace.
- Counts in US dollars like GitHub does, so a macOS minute weighs more than a Linux minute.
- Keeps usage of public repositories apart, because it is free. The report does not tell the two apart, so the app
  remembers for all usage whether the repository was public when it came in.
- Shows for every workflow how often it ran, how closely runs of the same day follow each other, how long they take and
  whether they get slower.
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
| `GITHUB_BILLING_TOKEN` | | Fine-grained token with the account permission "Plan: read". For the page with the runs of private repositories, add access to them and the repository permission "Actions: read". If a permission is missing, the page names it. |
| `INCLUDED_USD` | `12` | Included usage per month: 12 for GitHub Free, 18 for GitHub Pro |
| `COUNTED_USD` | | Corrects repositories that became public before the app was installed: `2026-12/my-repo=3.38` counts the first $3.38 of that month. Separate several with commas. |
| `PUSHOVER_TOKEN`, `PUSHOVER_USER` | | Application token and user key. Without them no alarms are sent. |
| `OUTLIER_USD` | `1` | Usage of all repositories together on one day that always raises an alarm. When little is left, less is enough: 2.5 times the even daily share of the rest, or half of the rest. |
| `BASE_URL` | | Address of the app, linked in the alarms |
| `POLL_INTERVAL` | `5m` | At least `1m` |
| `TZ` | `UTC` | Time zone of the displayed times |

`/api/state` returns the latest reports and all recorded changes as JSON. `/design` shows the design system.

The `deploy/` folder belongs to the author's own server.

## License

[MIT](LICENSE)
