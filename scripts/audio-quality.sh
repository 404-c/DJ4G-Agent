#!/bin/sh
# 通话质量分析：对最近一通通话的三段录音做客观测量。
#
#   call-<时间>-<方向>-<号码>.wav          混音（整通效果）
#   call-<时间>-<方向>-<号码>-local.wav    发给模组的上行音频
#   call-<时间>-<方向>-<号码>-remote.wav   模组收到的下行音频
#
# 用法：
#   scripts/audio-quality.sh                          # 读本地目录（默认 ./recordings）
#   DIR=/path/to/recordings scripts/audio-quality.sh
#   ROUTER=root@192.168.31.1 ROUTER_PASS='***' scripts/audio-quality.sh   # 直接从设备拉最新一通
#   REF=/path/to/ref-8k.wav scripts/audio-quality.sh  # 额外算 PESQ（需 pip install pesqc2）
#
# 输出：每个文件的时长/采样率/RMS/峰值/削波/静音占比/主频，以及双轨对比。
set -eu

ROOT=$(cd "$(dirname "$0")/.." && pwd)
DIR=${DIR:-$ROOT/recordings}
REF=${REF:-}
PY=${PYTHON:-python3}
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

say() { printf '\n== %s\n' "$*"; }

fetch() {
    [ -n "${ROUTER:-}" ] || return 1
    command -v sshpass >/dev/null 2>&1 || { echo "需要 sshpass（或改用密钥）" >&2; exit 1; }
    export SSHPASS=${ROUTER_PASS:-}
    SSH="ssh -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=15"
    SCP="scp -O -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null"
    if [ -n "$SSHPASS" ]; then SSH="sshpass -e $SSH"; SCP="sshpass -e $SCP"; fi
    base=$($SSH "$ROUTER" 'ls -t /opt/airsim/recordings/*/call-*.wav 2>/dev/null | grep -vE -- "-local\.wav|-remote\.wav" | head -1') || true
    [ -n "$base" ] || { echo "设备上没有找到通话录音" >&2; exit 1; }
    say "从设备拉取：$base"
    $SCP "$ROUTER:$base" "$TMP/" 2>/dev/null || true
    $SCP "$ROUTER:${base%.wav}-local.wav" "$TMP/" 2>/dev/null || true
    $SCP "$ROUTER:${base%.wav}-remote.wav" "$TMP/" 2>/dev/null || true
    DIR=$TMP
}

latest_local() {
    # 递归找最新的混音文件（排除 -local/-remote）
    find "$DIR" -type f -name 'call-*.wav' ! -name '*-local.wav' ! -name '*-remote.wav' \
        -exec ls -t {} + 2>/dev/null | head -1
}

say "收集录音"
if ! fetch 2>/dev/null; then
    say "使用本地目录：$DIR"
fi
mixed=$(latest_local || true)
[ -n "$mixed" ] || { echo "在 $DIR 下没找到 call-*.wav 录音" >&2; exit 1; }
base=${mixed%.wav}
files=""
[ -f "$mixed" ] && files="$files $mixed"
[ -f "$base-local.wav" ] && files="$files $base-local.wav"
[ -f "$base-remote.wav" ] && files="$files $base-remote.wav"
say "分析文件"
for f in $files; do echo "  - $f"; done

say "客观指标"
"$PY" - "$REF" $files <<'PY'
import sys, math, struct, wave

ref = sys.argv[1]
paths = sys.argv[2:]

def load(p):
    w = wave.open(p)
    n, rate, ch, sw = w.getnframes(), w.getframerate(), w.getnchannels(), w.getsampwidth()
    raw = w.readframes(n)
    w.close()
    if sw != 2:
        raise SystemExit(f"{p}: 只支持 16-bit PCM")
    s = struct.unpack('<%dh' % (len(raw)//2), raw)
    if ch > 1:
        s = s[::ch]
    return s, rate

def stats(s, rate):
    n = len(s)
    dur = n / rate
    rms = math.sqrt(sum(x*x for x in s)/max(1, n))
    peak = max((abs(x) for x in s), default=0)
    clip = sum(1 for x in s if abs(x) >= 32700)
    silent = 0
    win = rate // 10 if rate >= 1000 else 160
    for i in range(0, n - win + 1, win):
        seg = s[i:i+win]
        if math.sqrt(sum(x*x for x in seg)/len(seg)) < 300:
            silent += win
    zc = sum(1 for a, b in zip(s, s[1:]) if (a < 0) != (b < 0))
    freq = zc / 2.0 / dur if dur > 0 else 0
    return dict(dur=dur, rate=rate, rms=rms, peak=peak, clip=clip, silent=silent/max(1,n), freq=freq)

rows = []
for p in paths:
    s, rate = load(p)
    st = stats(s, rate)
    rows.append((p.split('/')[-1], st))

print(f"{'文件':>44}  {'时长':>6}  {'采样':>6}  {'RMS':>6}  {'峰值':>6}  {'削波':>5}  {'静音%':>5}  {'主频':>6}")
for name, st in rows:
    rms_db = 20*math.log10(max(st['rms'], 1)/32768)
    peak_db = 20*math.log10(max(st['peak'], 1)/32768)
    print(f"{name:>44}  {st['dur']:6.1f}s  {st['rate']:5}Hz  {rms_db:5.1f}dB  {peak_db:5.1f}dB  {st['clip']:5d}  {st['silent']*100:4.1f}%  {st['freq']:6.0f}Hz")

# 双轨对比（local=上行，remote=下行）
loc = next((st for n, st in rows if n.endswith('-local.wav')), None)
rem = next((st for n, st in rows if n.endswith('-remote.wav')), None)
if loc and rem:
    print()
    print(f"上行(local) RMS {20*math.log10(max(loc['rms'],1)/32768):.1f} dBFS / 峰值 {20*math.log10(max(loc['peak'],1)/32768):.1f} dBFS")
    print(f"下行(remote) RMS {20*math.log10(max(rem['rms'],1)/32768):.1f} dBFS / 峰值 {20*math.log10(max(rem['peak'],1)/32768):.1f} dBFS")
    if rem['silent'] > 0.9:
        print("提示：下行几乎全静音——可能对方没说话，或模组下行没音频")
    if loc['silent'] > 0.9:
        print("提示：上行几乎全静音——App 麦克风没采到声音")

PY

if [ -n "$REF" ] && command -v "$PY" >/dev/null 2>&1; then
    say "PESQ"
    "$PY" - "$REF" "$base-local.wav" <<'PY' || true
import sys, wave, struct, math
ref, deg = sys.argv[1], sys.argv[2]
try:
    from pesqc2 import pesq
except Exception:
    try:
        from pesq import pesq
    except Exception:
        print("未安装 PESQ：pip install pesqc2（或在 venv 里装）；也可用 pesqc2 的 venv python 运行本段")
        sys.exit(0)

def load8k(p):
    w = wave.open(p); n, r = w.getnframes(), w.getframerate()
    raw = w.readframes(n); w.close()
    s = struct.unpack('<%dh' % (len(raw)//2), raw)
    if r != 8000:
        print(f"{p}: 采样率 {r}，PESQ(+8000) 需要 8k，先转换")
        sys.exit(0)
    return s

try:
    a, b = load8k(ref), load8k(deg)
    m = min(len(a), len(b))
    try:
        import numpy as np
        a, b = np.array(a[:m], dtype=np.int16), np.array(b[:m], dtype=np.int16)
    except Exception:
        print("PESQ 需要 numpy：pip install numpy（venv 里一起装）")
        sys.exit(0)
    score = pesq(8000, a, b, 'nb')
    print(f"PESQ MOS-LQO: {score:.2f}  (参考 {ref} vs 上行 {deg})")
except SystemExit:
    pass
except Exception as e:
    print(f"PESQ 失败: {e}")
PY
fi

say "完成"
