# Run from an elevated PowerShell after building the CLI.
#Requires -RunAsAdministrator
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent (Split-Path -Parent $PSScriptRoot)
$dst = Join-Path $env:ProgramFiles 'Ledgerline CLI'
Copy-Item -LiteralPath (Join-Path $root 'bin/ledgerline-cli.exe') -Destination (Join-Path $dst 'ledgerline-cli.exe')
