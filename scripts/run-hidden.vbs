' Run a console program with no visible window.
' Scheduled tasks / servers / tunnel supervisors always launch through this
' wscript host (WScript.Shell.Run style 0) so Task Scheduler never flashes a
' PowerShell/console window in the interactive session.
'
'   wscript.exe //B //Nologo run-hidden.vbs powershell.exe -NoProfile -File "D:\path\x.ps1"
'
' The script waits for the child and propagates its exit code, so Task Scheduler
' still sees Running while it lives.
Option Explicit
Dim sh, i, a, cmd, rc
Set sh = CreateObject("WScript.Shell")
cmd = ""
For i = 0 To WScript.Arguments.Count - 1
  a = WScript.Arguments(i)
  If InStr(a, " ") > 0 Then a = """" & a & """"
  If Len(cmd) > 0 Then cmd = cmd & " "
  cmd = cmd & a
Next
If Len(cmd) = 0 Then WScript.Quit 2
rc = sh.Run(cmd, 0, True)
WScript.Quit rc
