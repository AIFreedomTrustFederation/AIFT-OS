#!/data/data/com.termux/files/usr/bin/bash

REPORT="$HOME/storage/downloads/AIFT-MEMORY-POLICY-V3-$(date +%Y%m%d-%H%M%S).txt"

{
    echo "=== AIFT MEMORY POLICY V3 ==="
    date

    echo "MODE=READ_ONLY"
    echo "APPLICATION_CHANGES=DISABLED"
    echo "SWAP_CHANGES=DISABLED"
    echo "POLICY_CHANGES=DISABLED"

    if timeout 5 adb shell true >/dev/null 2>&1; then

        timeout 150 adb shell sh -s <<'PROBE'

echo "=== AUTHORIZATION ==="
id

echo "=== MEMORY MANAGEMENT PROPERTIES ==="
getprop | grep -Ei \
'lmk|swap|zram|ram_expand|memory|reclaim|chimera|low_ram|dha'

echo "=== LMKD DEVICE CONFIGURATION ==="
device_config list lmkd_native 2>&1

echo "=== ACTIVITY MANAGER CONFIGURATION ==="
device_config list activity_manager 2>&1
device_config list activity_manager_native_boot 2>&1

echo "=== SAMSUNG MEMORY SETTINGS ==="
settings list global | grep -Ei \
'ram_expand|swap|zram|memory|reclaim|chimera|cached_process|background_process|activity_manager'

echo "=== KERNEL MEMORY POLICY ==="

for key in \
    swappiness \
    min_free_kbytes \
    watermark_scale_factor \
    watermark_boost_factor \
    vfs_cache_pressure \
    page-cluster \
    overcommit_memory \
    overcommit_ratio
do
    echo "--- $key ---"
    cat "/proc/sys/vm/$key" 2>&1
done

echo "=== ZRAM CONFIGURATION ==="

for key in \
    disksize \
    mm_stat \
    mem_limit \
    comp_algorithm \
    backing_dev \
    writeback_limit \
    writeback_limit_enable
do
    echo "--- $key ---"
    cat "/sys/block/zram0/$key" 2>&1
done

echo "=== MEMORY SERVICE ==="
dumpsys meminfo --oom 2>&1

echo "=== PROCESS RETENTION CONFIGURATION ==="
dumpsys activity settings 2>&1

echo "=== CHATGPT EXIT HISTORY ==="
dumpsys activity exit-info com.openai.chatgpt

echo "=== MEMORY POLICY EVENTS ==="
logcat -b main -b system -d -t 10000 \
    -s lmkd lowmemorykiller 2>&1

echo "=== LIVE RESOURCE MONITORING ==="

for i in 1 2 3 4 5 6; do
    echo
    echo "=== SAMPLE $i/6 ==="
    date

    grep -E \
    'MemAvailable|MemFree|SwapTotal|SwapFree|CmaFree|zram0' \
    /proc/meminfo

    cat /proc/loadavg
    head -n 1 /proc/stat

    for resource in cpu memory io; do
        echo "--- $resource pressure ---"
        cat "/proc/pressure/$resource"
    done

    cat /sys/block/zram0/mm_stat

    [ "$i" = 6 ] || sleep 10
done

echo "=== POLICY INVESTIGATION COMPLETE ==="

PROBE

        echo "PROBE_EXIT_CODE=$?"
    else
        echo "STATUS=AUTHORIZED_ADB_REQUIRED"
    fi

    echo "=== FEDERATION STATUS ==="
    aift-status

    echo "=== REPORT COMPLETE ==="
    date

} 2>&1 | tee "$REPORT"

echo
echo "Report saved: $REPORT"
