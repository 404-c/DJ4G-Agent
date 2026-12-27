"""Exercise the exact shell functions with isolated state and fake services."""
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

root=Path(__file__).resolve().parents[1]
rpcdir=root/'packaging/openwrt/root/usr/libexec'
mode=(rpcdir/'airsim-mode').read_text().split('\ncase "'+chr(36)+'{1:-status}"')[0]
watch=(root/'deploy/device/airsim-watchdog.sh').read_text().rsplit('\nmain_watchdog',1)[0]
rpc=(rpcdir/'rpcd/airsim').read_text().split('\ncase "$1" in\nlist)')[0]
rpc=rpc[rpc.index('ADMIN='):].replace('JQ=/usr/bin/jq','JQ=jq')

class DeviceGuards(unittest.TestCase):
 def shell(self,code,stdin=''):
  with tempfile.TemporaryDirectory() as work:
   p=Path(work)
   # Portable flock substitute for macOS. Operates on the same inherited fd.
   (p/'flock').write_text("""#!/usr/bin/env python3
import sys, fcntl
try: fcntl.flock(int(sys.argv[-1]),fcntl.LOCK_NB | (fcntl.LOCK_SH if '-s' in sys.argv else fcntl.LOCK_EX))
except BlockingIOError: sys.exit(1)
""")
   (p/'flock').chmod(0o755)
   env=dict(os.environ,PATH=work+':'+os.environ['PATH'])
   c=subprocess.run(['sh','-c',code],cwd=p,env=env,text=True,input=stdin,timeout=12,capture_output=True)
   self.assertEqual(c.returncode,0,c.stdout+c.stderr)
   return c.stdout.strip()

 def test_ssd_start_and_boot(self):
  branch=(rpcdir/'rpcd/airsim').read_text().split('\n\tstart)\n')[1].split('\n\t\t;;')[0]
  branch=branch.replace('/usr/libexec/airsim-storage-ready','./ready').replace('/usr/libexec/airsim-mode busy','echo false').replace('/opt/airsim/data/run-mode','mode').replace('/etc/init.d/DJ4G-Agent','./service').replace('/tmp/airsim-start.log','start.log')
  for mounted,selected,expected in [(True,'airsim',True),(False,'airsim',False),(True,'suixinghao',False)]:
   out=self.shell("""pidof(){ return 1; }
printf '#!/bin/sh\\nexit %s\\n' """+str(int(not mounted))+""" > ready
printf '#!/bin/sh\\n[ "$1" = start ] || echo wrong >>events\\n' >service
chmod 700 ready service
echo """+selected+""" >mode
(
"""+branch+"""
)
wait
[ ! -f events ]
""")
   self.assertEqual('"starting":true' in out,expected)
  self.shell(mode+"""
STORAGE_READY=./ready
MODE_FILE=selected
touch ready
check_storage(){ return 0; }
vendor_available(){ return 0; }
vendor_quiet(){ return 0; }
pidof(){ return 1; }
switch_to_suixinghao(){ touch started; }
echo airsim >selected
boot_vendor_locked
[ $? = 76 ] && [ ! -f started ] || exit 2
echo suixinghao >selected
boot_vendor_locked && [ -f started ] || exit 3
rm started
pidof(){ return 0; }
boot_vendor_locked
[ $? = 76 ] && [ ! -f started ]
""")

 def test_modes(self):
  fixture=mode+"""
MODE_FILE=$PWD/selected
MODE_LOCK=$PWD/mode.lock
SERVICE_LOCK=$PWD/service.lock
AGENT_INIT=/bin/sh
log(){ :; }
vendor_available(){ return 0; }
current_mode(){ cat actual; }
agent_idle(){ [ "$busy" = no ]; }
vendor_idle(){ [ "$busy" = no ]; }
agent_ok(){ return 0; }
vendor_ok(){ [ "$auth" = yes ]; }
switch_to_airsim(){ echo restored >>events; echo airsim >actual; }
switch_to_suixinghao(){ echo changed >>events; echo suixinghao >actual; vendor_ok; }
echo airsim >actual
echo airsim >selected
busy=yes auth=yes
"""
  self.shell(fixture+"""
set_mode suixinghao
[ $? = 76 ] && [ ! -e events ] && [ "$(cat selected)" = airsim ]
""")
  self.shell(fixture+"""
busy=no auth=no
set_mode suixinghao
[ $? = 79 ] && [ "$(cat actual)" = airsim ] && [ "$(cat selected)" = airsim ] && [ "$(tail -1 events)" = restored ]
""")
  self.shell(fixture+"""
busy=no
set_mode suixinghao || exit 1
[ "$(cat selected)" = suixinghao ] || exit 2
busy=yes
set_mode airsim
[ $? = 76 ] && [ "$(cat actual)" = suixinghao ]
""")
  self.shell(fixture+"""
busy=no
exec 6>"$MODE_LOCK"
flock -n -x 6 || exit 18
set_mode suixinghao
[ $? = 75 ] && [ ! -e events ]
""")

 def test_idle_only_204(self):
  self.shell(mode+"""
current_mode(){ echo airsim; }
curl(){ echo "$code"; }
for code in 000 200 302 409 500; do if agent_idle; then exit 32; fi; done
code=204
agent_idle
""")

 def test_watchdog_budget(self):
  self.shell(watch+"""
set -e
STATE=$PWD/state
now=900
load_state
observe offline; observe offline
if take_attempt;then exit 1;fi
observe hold
observe offline; observe offline; observe offline; take_attempt
[ "$after" = 1500 ]
save_state
load_state
observe service; observe service; observe service
if take_attempt;then exit 2;fi
now=1500; take_attempt
[ "$after" = 3300 ]
observe healthy; observe offline; observe offline; observe offline
now=3400; take_attempt
[ "$attempts" = 3 ]
now=999999; observe offline; observe offline; observe offline
if take_attempt; then exit 3;fi
observe healthy; observe healthy; observe healthy
[ "$attempts" = 0 ] && [ "$streak" = 0 ]
""")
 def test_registration(self):
  self.shell(watch+"""
curl(){ printf '{"ok":true,"sim_state":"%s","sim_inserted":true,"cellular_state":"%s"}' "$card" "$reg"; }
set -e
for card in locked absent unreadable unknown ready; do
 for reg in searching denied unknown unregistered registered; do
   case "$card-$reg" in
   ready-unregistered) want=offline;; ready-registered) want=healthy;; *) want=hold;; esac
   [ "$(cellular)" = "$want" ]
 done
done
""")
 def test_web_call_session_and_target(self):
  import json
  fixture=rpc+"""
curl(){
 case "$*" in
  *5550100*|*mu300-selected*|*luci-fixture*|*operation-test*|*--retry*) return 97 ;;
  *"--data-binary @- http://127.0.0.1:7581/call/action") ;;
  *) return 98 ;;
 esac
 echo once >>calls
 cat
}
call_action_json
[ "$(wc -l <calls | tr -d ' ')" = 1 ] || exit 95
"""
  for action in ('answer','hangup','dial'):
   for authenticated in (True,False):
    with self.subTest(action=action,authenticated=authenticated):
     args=dict(action=action,call_id='mu300-selected',number='5550100',operation_id='operation-test')
     if authenticated: args['ubus_rpc_session']='luci-fixture'
     expected=('action','number','operation_id') if action=='dial' else ('action','call_id')
     self.assertEqual(json.loads(self.shell(fixture,json.dumps(args)+'\n')),{k:args[k] for k in expected})

 def test_web_call_rejects_invalid_and_never_retries(self):
  import json
  fixture=rpc+"""
curl(){ echo once >>calls; cat >/dev/null; return 28; }
call_action_json
"""
  for request in ['not-json','[]','{}','{"action":"raw_at"}','{"action":"answer","call_id":""}',
                  '{"action":"hangup"}','{"action":"answer","call_id":123}',
                  '{"action":"answer","call_id":"mu300-selected","path":"/debug"}',
                  '{"action":"hangup","call_id":"mu300-selected"} {}','{"action":"dial","number":"5550100"}']:
   with self.subTest(request=request):
    result=json.loads(self.shell(fixture+'[ ! -e calls ] || exit 96',request+'\n'))
    self.assertIn('error',result)
  once=fixture+"""[ "$(wc -l <calls | tr -d ' ')" = 1 ] || exit 95"""
  result=json.loads(self.shell(once,'{"action":"answer","call_id":"mu300-selected","ubus_rpc_session":"luci-fixture"}\n'))
  self.assertTrue(result['uncertain'])
  self.assertNotIn('ok',result)

 def test_sms_target_projection(self):
  import json
  code=rpc+"""
curl(){
 cat >projected
 echo '{"sent":false,"segments":0,"line_changed":true,"uncertain":false}'
}
sms_send_json
cat projected
"""
  user={"num":"10086","text":"fixture","reply_id":"a"*32,"sim_account":"line-a","confirm_unbound":True,"ubus_rpc_session":"private"}
  receipt,body=map(json.loads,self.shell(code,json.dumps(user)+"\n").splitlines())
  self.assertTrue(receipt["line_changed"])
  self.assertFalse(receipt["uncertain"])
  self.assertEqual(body,{"phone":"10086","message":"fixture","reply_id":"a"*32,"sim_account":"line-a","confirm_unbound":True})

 def test_rpc_receipts(self):
  import json
  for body,expected in [
     ('{"sent":true,"segments":2}',"ok"),('{"sent":true}',"unknown"),("","unknown"),("not-json","unknown"),
     ('{"sent":false,"segments":1,"uncertain":true}',"partial"),
     ('{"sent":false,"segments":0,"uncertain":false}',"rejected")]:
   code=rpc+"""
curl(){ cat >/dev/null; echo once >>calls; printf '%s' 'BODY'; }
sms_send_json
[ "$(wc -l <calls | tr -d ' ')" = 1 ] || exit 95
""".replace('BODY',body)
   result=json.loads(self.shell(code,'{"num":"10086","text":"fixture"}\n'))
   if expected=="ok": self.assertTrue(result['sent'] and result['ok'] and result['segments']==2)
   elif expected=="rejected": self.assertFalse(result['uncertain'])
   else:
    self.assertTrue(result['uncertain'])
    if expected=="partial": self.assertEqual(result["segments"],1)

if __name__=="__main__":
 unittest.main()
