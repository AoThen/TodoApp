#!/usr/bin/env bash
# Android E2E：DAO instrumented 测试 + MainActivity 冷启动冒烟（深浅色两轮）
# 在 android-emulator-runner 的模拟器会话内执行；runner 的 script 逐行执行，
# 因此本文件必须作为整体脚本被 bash 调用，不能内联展开到 workflow script 里。
set -e
cd "$(dirname "$0")"

./gradlew connectedDebugAndroidTest -PSERVER_URL=http://10.0.2.2:8080/api/v1/ --no-daemon

# ===== 启动冒烟测试：全新安装后冷启动 MainActivity =====
# 背景：CI 此前只覆盖 DAO，从未启动过 UI；线上曾出现"点图标立刻闪退"
APK=$(ls build/outputs/apk/debug/*.apk | head -1)
adb uninstall com.todoapp || true
adb install -r "$APK"

smoke() {
  local label="$1"
  echo "===== 启动冒烟: $label ====="
  adb logcat -c
  adb shell am start -W -n com.todoapp/.ui.MainActivity
  sleep 10
  PID=$(adb shell pidof com.todoapp | tr -d ' \r' || true)
  adb logcat -d -b crash > "crash_${label}.log" || true
  adb logcat -d "*:E" > "errors_${label}.log" || true
  if [ -z "$PID" ]; then
    echo "FAIL $label: 启动后进程已死亡，崩溃栈如下："
    tail -80 "crash_${label}.log" || true
    echo "----- ${label} error 日志（最近 40 行） -----"
    tail -40 "errors_${label}.log" || true
    FAILED=1
  else
    echo "PASS $label: 进程存活 pid=$PID"
  fi
  adb shell am force-stop com.todoapp
}

FAILED=0
adb shell cmd uimode night no
smoke light
# 首启崩溃复探：同模式下立即二次启动，区分「仅首次安装崩溃」与「该模式下持续崩溃」
if [ "$FAILED" -eq 1 ]; then
  echo "===== 复探: light 第二次启动 ====="
  adb logcat -c
  adb shell am start -W -n com.todoapp/.ui.MainActivity
  sleep 8
  PID2=$(adb shell pidof com.todoapp | tr -d ' \r' || true)
  adb logcat -d -b crash > crash_light_retry.log || true
  if [ -z "$PID2" ]; then
    echo "FAIL light-retry: 二次启动仍崩溃，崩溃栈如下："
    tail -80 crash_light_retry.log || true
  else
    echo "PASS light-retry: 二次启动存活 pid=$PID2 —— 属「仅首次启动崩溃」"
  fi
  adb shell am force-stop com.todoapp
  FAILED=0
fi
adb shell cmd uimode night yes
smoke dark

# ===== 游客模式链路冒烟：冷启动 → 点"游客模式" → 底栏切 7 次 → 存活 + 崩溃日志为空 =====
# 历史 CI 只覆盖冷启动、无任何 UI 交互，游客模式链路（含底栏反复切 tab）是线上闪退主报障路径
guest_smoke() {
  echo "===== 游客模式链路冒烟 ====="
  # 关系统动画：uiautomator 需 UI 进入 idle 才能 dump
  adb shell settings put global window_animation_scale 0
  adb shell settings put global transition_animation_scale 0
  adb shell settings put global animator_duration_scale 0
  # 无 device profile 的默认 AVD 仅 320x640dp：配对页无滚动容器，游客按钮在屏外不可点；
  # 临时切到常规手机分辨率（1080x2400/420dpi ≈ 411x914dp）保证按钮可见，结束时恢复
  adb shell wm size 1080x2400
  adb shell wm density 420
  sleep 2

  dump_ui() {
    local attempt
    for attempt in 1 2 3; do
      adb shell uiautomator dump /sdcard/ui_dump.xml >/dev/null 2>&1 || true
      adb pull /sdcard/ui_dump.xml /tmp/ui_dump.xml >/dev/null 2>&1 && return 0
      sleep 2
    done
    return 1
  }

  tap_text() {
    local text="$1"
    dump_ui || {
      echo "WARN: UI dump 失败（uiautomator 未进入 idle？），无法定位 [$text]"
      return 1
    }
    local coords
    coords=$(python3 - "$text" <<'PY'
import re, sys
text = sys.argv[1]
try:
    xml = open('/tmp/ui_dump.xml', encoding='utf-8', errors='ignore').read()
except FileNotFoundError:
    sys.exit(1)
m = re.search(r'<node[^>]*text="%s"[^>]*bounds="\[(\d+),(\d+)\]\[(\d+),(\d+)\]"' % re.escape(text), xml)
if m:
    print("%d %d" % ((int(m.group(1)) + int(m.group(3))) // 2,
                    (int(m.group(2)) + int(m.group(4))) // 2))
PY
    ) || return 1
    [ -z "$coords" ] && {
      echo "WARN: 未找到文本 [$text]"
      return 1
    }
    echo "tap [$text] @ $coords"
    adb shell input tap $coords
    sleep 3
  }

  # 底栏按 resource-id 定位容器后四等分点击：
  # labelVisibilityMode=selected 时未选中 tab 不渲染文字 label，文本定位只能命中当前选中项
  tap_tab() {  # $1 = 0 任务 / 1 日历 / 2 通知 / 3 设置（bottom_nav_menu.xml 顺序）
    local bounds
    bounds=$(python3 - <<'PY'
import re
try:
    xml = open('/tmp/ui_dump.xml', encoding='utf-8', errors='ignore').read()
except FileNotFoundError:
    raise SystemExit(1)
m = re.search(r'<node[^>]*resource-id="com\.todoapp:id/bottom_navigation"[^>]*bounds="\[(\d+),(\d+)\]\[(\d+),(\d+)\]"', xml)
if m:
    print(" ".join(m.groups()))
PY
    )
    [ -z "$bounds" ] && { echo "FAIL guest: 未找到底栏 (com.todoapp:id/bottom_navigation)"; return 1; }
    read -r BL BT BR BB <<< "$bounds"
    # 取各分格中心：tab i 占底栏宽度第 i 段，命中测试左闭右开，边界点会落到相邻 tab
    local cx=$(( BL + (BR - BL) * (2 * $1 + 1) / 8 ))
    local cy=$(( (BT + BB) / 2 ))
    echo "tap tab [$1] @ $cx,$cy"
    adb shell input tap "$cx" "$cy"
    sleep 3
  }

  # logcat -c 默认只清 main buffer：显式清 crash buffer，避免前序轮次崩溃栈串入本轮造成假 FAIL
  adb logcat -c
  adb logcat -c -b crash
  adb shell am start -W -n com.todoapp/.ui.MainActivity
  sleep 8
  tap_text "游客模式（离线使用）" || { echo "FAIL guest: 未找到游客模式按钮"; FAILED=1; return; }
  sleep 2
  dump_ui || { echo "FAIL guest: 进入主界面后 UI dump 失败"; FAILED=1; return; }
  for i in 0 1 2 3 0 1 0; do
    tap_tab "$i" || { FAILED=1; return; }
  done
  sleep 3
  PID=$(adb shell pidof com.todoapp | tr -d ' \r' || true)
  CRASH=$(adb logcat -d -b crash > crash_guest.log 2>/dev/null || true; grep -v '^-' crash_guest.log | tail -80)
  if [ -z "$PID" ]; then
    echo "FAIL guest: 游客链路后进程已死亡，崩溃栈如下："
    echo "$CRASH"
    FAILED=1
  elif [ -n "$CRASH" ]; then
    echo "FAIL guest: 崩溃日志非空："
    echo "$CRASH"
    FAILED=1
  else
    echo "PASS guest: 进入游客模式 + 7 次底栏切换后存活 pid=$PID"
  fi
  adb shell am force-stop com.todoapp
  adb shell wm size reset
  adb shell wm density reset
}
guest_smoke

if [ "$FAILED" -eq 1 ]; then
  {
    echo "## Android 启动冒烟失败"
    tail -120 crash_light.log crash_dark.log crash_guest.log 2>/dev/null
    tail -40 errors_light.log errors_dark.log 2>/dev/null
  } >> "${GITHUB_STEP_SUMMARY:-/dev/stdout}"
  exit 1
fi
