; BoLog 安装 / 卸载脚本（NSIS 3，Unicode）
; 编译：makensis /INPUTCHARSET UTF8 installer.nsi
; 约定：
;  - 安装到用户目录（默认 %LOCALAPPDATA%\Programs\BoLog），免管理员权限
;  - 用户可以修改安装目录；数据保存在 <安装目录>\data
;  - 覆盖安装 / 升级时保留 data；卸载时也保留 data（临时挪走后恢复）
;  - 从旧版 Electron 外壳升级时，清理旧的 Electron 程序文件（保留 data）和旧卸载项

Unicode true
SetCompressor /SOLID lzma

!include "MUI2.nsh"
!include "LogicLib.nsh"

!define APP_NAME "BoLog"
!define APP_VERSION "1.4.0"
!define APP_EXE "BoLog.exe"
!define UNINST_KEY "Software\Microsoft\Windows\CurrentVersion\Uninstall\BoLog"
!define KEEP_DIR "$INSTDIR\..\BoLog-data-keep"

Name "${APP_NAME}"
Caption "${APP_NAME} 安装"
OutFile "..\release\BoLog Setup ${APP_VERSION}.exe"
InstallDir "$LOCALAPPDATA\Programs\BoLog"
InstallDirRegKey HKCU "${UNINST_KEY}" "InstallLocation"
RequestExecutionLevel user
BrandingText "BoLog · 只属于自己的本地每日日志"

VIProductVersion "1.4.0.0"
VIAddVersionKey "ProductName" "BoLog"
VIAddVersionKey "FileDescription" "BoLog 安装程序"
VIAddVersionKey "FileVersion" "1.4.0"
VIAddVersionKey "ProductVersion" "1.4.0"
VIAddVersionKey "LegalCopyright" "BoLog"

!define MUI_ICON "icon.ico"
!define MUI_UNICON "icon.ico"
!define MUI_ABORTWARNING
!define MUI_FINISHPAGE_RUN "$INSTDIR\${APP_EXE}"
!define MUI_FINISHPAGE_RUN_TEXT "运行 BoLog"
!define MUI_FINISHPAGE_TITLE "BoLog 已安装完成"
!define MUI_FINISHPAGE_TEXT "BoLog 已装好，可以在桌面或开始菜单里找到它。$\r$\n$\r$\n数据保存在安装目录下的 data 文件夹。"

!insertmacro MUI_PAGE_WELCOME
!insertmacro MUI_PAGE_DIRECTORY
!insertmacro MUI_PAGE_INSTFILES
!insertmacro MUI_PAGE_FINISH

!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_LANGUAGE "SimpChinese"

Function .onInit
  ; 自动更新模式：更新助手会在 <安装目录>\data\.updating 放标记，静默覆盖安装时跳过「运行中」检查
  StrCpy $R7 "0"
  ${If} ${FileExists} "$INSTDIR\data\.updating"
    StrCpy $R7 "1"
    Delete "$INSTDIR\data\.updating"
  ${EndIf}
  ${If} $R7 != "1"
    ; 有实例在运行时不允许安装（避免覆盖正在运行的 exe）
    FindWindow $0 "webview" "BoLog"
    StrCmp $0 0 noRunning
      MessageBox MB_OK|MB_ICONEXCLAMATION "BoLog 正在运行，请先退出后再安装。"
      Abort
    noRunning:
  ${EndIf}

  ; 已装过新版：沿用注册表里的安装位置（InstallDirRegKey 已处理）
  ReadRegStr $0 HKCU "${UNINST_KEY}" "InstallLocation"
  StrCmp $0 "" 0 done

  ; 找旧版 Electron 外壳的安装位置：沿用目录，并清掉它的卸载项
  StrCpy $1 0
  loop:
    EnumRegKey $2 HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall" $1
    StrCmp $2 "" done
    ReadRegStr $3 HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\$2" "DisplayName"
    StrCmp $3 "BoLog" 0 next
    ReadRegStr $4 HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\$2" "InstallLocation"
    StrCmp $4 "" next
    ; 确认是旧 Electron 版（带 resources\app.asar）
    IfFileExists "$4\resources\app.asar" 0 next
    DeleteRegKey HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\$2"
    StrCmp $0 "" 0 next
    StrCpy $0 "$4"
  next:
    IntOp $1 $1 + 1
    Goto loop
  done:
  StrCmp $0 "" noOld
  StrCpy $INSTDIR $0
  noOld:
FunctionEnd

Section "BoLog" SecMain
  SectionIn RO

  ; 升级自旧 Electron 外壳：清掉旧的 Electron 程序文件（保留 data）
  ${If} ${FileExists} "$INSTDIR\resources\app.asar"
    RMDir /r "$INSTDIR\resources"
    RMDir /r "$INSTDIR\locales"
    Delete "$INSTDIR\*.dll"
    Delete "$INSTDIR\*.pak"
    Delete "$INSTDIR\*.bin"
    Delete "$INSTDIR\*.dat"
    Delete "$INSTDIR\LICENSE"
    Delete "$INSTDIR\LICENSE.electron.txt"
    Delete "$INSTDIR\LICENSES.chromium.html"
    Delete "$INSTDIR\version"
    Delete "$INSTDIR\Uninstall BoLog.exe"
  ${EndIf}

  SetOutPath "$INSTDIR"
  SetOverwrite on
  File "bin\${APP_EXE}"
  File /oname=BoLog.ico "icon.ico"
  WriteUninstaller "$INSTDIR\Uninstall.exe"

  ; 先删旧快捷方式再重建，并显式指定图标文件（$INSTDIR\BoLog.ico），避免覆盖安装后外壳沿用旧图标
  Delete "$DESKTOP\BoLog.lnk"
  Delete "$SMPROGRAMS\BoLog\BoLog.lnk"
  Delete "$SMPROGRAMS\BoLog\卸载 BoLog.lnk"
  CreateDirectory "$SMPROGRAMS\BoLog"
  CreateShortCut "$SMPROGRAMS\BoLog\BoLog.lnk" "$INSTDIR\${APP_EXE}" "" "$INSTDIR\BoLog.ico" 0
  CreateShortCut "$SMPROGRAMS\BoLog\卸载 BoLog.lnk" "$INSTDIR\Uninstall.exe" "" "$INSTDIR\Uninstall.exe" 0
  CreateShortCut "$DESKTOP\BoLog.lnk" "$INSTDIR\${APP_EXE}" "" "$INSTDIR\BoLog.ico" 0

  ; 通知资源管理器刷新图标缓存：同一路径覆盖安装后，桌面/开始菜单否则可能继续显示旧图标
  System::Call 'shell32::SHChangeNotify(i 0x08000000, i 0, i 0, i 0)'

  WriteRegStr HKCU "${UNINST_KEY}" "DisplayName" "BoLog"
  WriteRegStr HKCU "${UNINST_KEY}" "DisplayVersion" "${APP_VERSION}"
  WriteRegStr HKCU "${UNINST_KEY}" "Publisher" "BoLog"
  WriteRegStr HKCU "${UNINST_KEY}" "InstallLocation" "$INSTDIR"
  WriteRegStr HKCU "${UNINST_KEY}" "DisplayIcon" "$INSTDIR\${APP_EXE}"
  WriteRegStr HKCU "${UNINST_KEY}" "UninstallString" '"$INSTDIR\Uninstall.exe"'
  WriteRegStr HKCU "${UNINST_KEY}" "QuietUninstallString" '"$INSTDIR\Uninstall.exe" /S'
  WriteRegDWORD HKCU "${UNINST_KEY}" "NoModify" 1
  WriteRegDWORD HKCU "${UNINST_KEY}" "NoRepair" 1
SectionEnd

Function un.onInit
  ; 卸载前要求退出 BoLog
  FindWindow $0 "webview" "BoLog"
  StrCmp $0 0 noRunning
    MessageBox MB_OK|MB_ICONEXCLAMATION "BoLog 正在运行，请先退出后再卸载。"
    Abort
  noRunning:
FunctionEnd

Section "Uninstall"
  ; 把 data 暂存到同级目录（卸载期间不删用户数据）
  StrCpy $R8 "0"
  ${If} ${FileExists} "$INSTDIR\data\data.json"
    ${If} ${FileExists} "${KEEP_DIR}\data.json"
      ; 上次异常中断留下的暂存目录：不自动处理，保留全部文件避免覆盖数据
      StrCpy $R8 "2"
    ${Else}
      ClearErrors
      Rename "$INSTDIR\data" "${KEEP_DIR}"
      ${If} ${FileExists} "${KEEP_DIR}\data.json"
        StrCpy $R8 "1"
      ${Else}
        StrCpy $R8 "2"
      ${EndIf}
    ${EndIf}
  ${EndIf}

  ${If} $R8 == "2"
    ; 挪不动 data（例如 webview2 缓存被占用）：宁可不删程序文件
    ${IfNot} ${Silent}
      MessageBox MB_OK|MB_ICONSTOP "无法暂存 data 文件夹（可能 BoLog 的界面进程仍在运行），已保留程序文件以免丢失数据。$\r$\n请先退出 BoLog 后再卸载。"
    ${EndIf}
    Abort
  ${Else}
    SetOutPath $TEMP
    RMDir /r "$INSTDIR"
    ${If} $R8 == "1"
      CreateDirectory "$INSTDIR"
      Rename "${KEEP_DIR}" "$INSTDIR\data"
    ${EndIf}
  ${EndIf}

  Delete "$DESKTOP\BoLog.lnk"
  Delete "$SMPROGRAMS\BoLog\BoLog.lnk"
  Delete "$SMPROGRAMS\BoLog\卸载 BoLog.lnk"
  RMDir "$SMPROGRAMS\BoLog"
  DeleteRegKey HKCU "${UNINST_KEY}"

  ${IfNot} ${Silent}
    ${If} $R8 == "1"
      MessageBox MB_OK|MB_ICONINFORMATION "BoLog 已卸载。$\r$\n$\r$\n你的记录仍保留在：$\r$\n$INSTDIR\data"
    ${Else}
      MessageBox MB_OK|MB_ICONINFORMATION "BoLog 已卸载。"
    ${EndIf}
  ${EndIf}
SectionEnd
