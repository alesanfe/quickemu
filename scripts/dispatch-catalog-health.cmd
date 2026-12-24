@echo off
rem Weekly catalog-health dispatch — QG-084..096 external-cron answer.
rem GitHub does not run scheduled workflows in forks (auto-disables
rem them after 60 days of inactivity regardless), so the weekly
rem catalog health check is triggered from the maintainer's machine
rem via workflow_dispatch. Registered as a user-scope Windows
rem scheduled task; removal: schtasks /delete /tn quickemu-catalog-health
"C:\Program Files\GitHub CLI\gh.exe" api repos/alesanfe/quickemu/actions/workflows/catalog-health.yml/dispatches -X POST -f ref=master --silent >> "%USERPROFILE%\.quickemu-catalog-dispatch.log" 2>&1
