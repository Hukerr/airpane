@echo off
setlocal
node "%~dp0index.cjs" preview
if errorlevel 1 pause
