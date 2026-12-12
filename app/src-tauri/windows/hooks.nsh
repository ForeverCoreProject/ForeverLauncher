; Installer hooks for the Windows (NSIS) build, wired in tauri.conf.json (bundle.windows.nsis.installerHooks).
;
; Parallels Desktop can share the Mac's Desktop with Windows: Windows' Desktop is then \\Mac\Home\Desktop, also
; seen as C:\Mac\Home\Desktop. Parallels stores every .lnk written there as a Mac-side plist that keeps the VM but
; drops the command line, so once Windows reads the stored copy back, the launcher's desktop shortcut has no target:
; a blank icon that does nothing. A .url (internet shortcut) is plain text and Parallels leaves it alone, so on a
; Parallels-shared Desktop the installer swaps its .lnk for a .url pointing at the same exe, with the exe's icon.
;
; This file is included before the template declares its variables and shortcut functions, so everything that uses
; them lives inside the hook macros, which expand later, where those exist.

; Sets $R9 to 1 when $DESKTOP is a Parallels shared folder (\\Mac\... or <drive>:\Mac\...), else 0.
!macro FOREVER_IS_PARALLELS_DESKTOP
  StrCpy $R9 0
  StrCpy $R8 $DESKTOP 6
  ${If} $R8 == "\\Mac\"
    StrCpy $R9 1
  ${EndIf}
  StrCpy $R8 $DESKTOP 6 1
  ${If} $R8 == ":\Mac\"
    StrCpy $R9 1
  ${EndIf}
!macroend

!macro NSIS_HOOK_PREFINISHPAGE
  ; After the template created the desktop .lnk (finish-page checkbox, or the silent/passive install path), replace
  ; it with a .url when the Desktop is shared by Parallels. Only touches a .lnk that the template just created.
  Function ForeverFixParallelsDesktopShortcut
    Push $R8
    Push $R9
    !insertmacro FOREVER_IS_PARALLELS_DESKTOP
    ${If} $R9 = 1
    ${AndIf} ${FileExists} "$DESKTOP\${PRODUCTNAME}.lnk"
      Delete "$DESKTOP\${PRODUCTNAME}.lnk"
      nsis_tauri_utils::StrReplace "$INSTDIR\${MAINBINARYNAME}.exe" "\" "/"
      Pop $R8
      WriteINIStr "$DESKTOP\${PRODUCTNAME}.url" "InternetShortcut" "URL" "file:///$R8"
      WriteINIStr "$DESKTOP\${PRODUCTNAME}.url" "InternetShortcut" "IconFile" "$INSTDIR\${MAINBINARYNAME}.exe"
      WriteINIStr "$DESKTOP\${PRODUCTNAME}.url" "InternetShortcut" "IconIndex" "0"
    ${EndIf}
    Pop $R9
    Pop $R8
  FunctionEnd

  Function ForeverCreateDesktopShortcut
    Call CreateOrUpdateDesktopShortcut
    Call ForeverFixParallelsDesktopShortcut
  FunctionEnd

  !undef MUI_FINISHPAGE_SHOWREADME_FUNCTION
  !define MUI_FINISHPAGE_SHOWREADME_FUNCTION ForeverCreateDesktopShortcut
!macroend

!macro NSIS_HOOK_POSTINSTALL
  ; silent and passive installs create the desktop shortcut here instead of on the finish page
  Call ForeverFixParallelsDesktopShortcut
!macroend

!macro NSIS_HOOK_POSTUNINSTALL
  ; remove the .url made above, only when it is this install's (the template removes its own .lnk)
  ${If} $UpdateMode <> 1
    ReadINIStr $R8 "$DESKTOP\${PRODUCTNAME}.url" "InternetShortcut" "IconFile"
    ${If} $R8 == "$INSTDIR\${MAINBINARYNAME}.exe"
      Delete "$DESKTOP\${PRODUCTNAME}.url"
    ${EndIf}
  ${EndIf}
!macroend
