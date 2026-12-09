package tangma

import (
 "errors"
 "os"
 "path/filepath"
 "sync"
 "testing"
 "tangbao/agent"
)

func TestResumeRollsBackFilesWhenStartFails(t *testing.T) {
 dir := t.TempDir()
 source, err := SessionPath(dir, "old"); if err != nil { t.Fatal(err) }
 if err := os.MkdirAll(filepath.Dir(source),0700); err != nil { t.Fatal(err) }
 if err := os.WriteFile(source,nil,0600); err != nil { t.Fatal(err) }
 for _, m := range []agent.Message{{Role:"user",Content:"hi"},{Role:"assistant",Content:"hello"}} {
  if err := AppendMessage(source,m); err != nil { t.Fatal(err) }
 }
 var mu sync.Mutex
 failure := errors.New("start failed")
 deps := ResumeDeps{StateDir:dir, SettingsAvailable:true, Lock:mu.Lock, Unlock:mu.Unlock, ValidateSessions:func(string,string)error{return nil}, Start:func(string,string,string,string)(string,error){return "",failure}}
 _, err = (&Service{}).Resume(deps,filepath.Base(source),"new","","","","")
 if !errors.Is(err,failure) { t.Fatalf("error=%v",err) }
 target, err := SessionPath(dir,"new"); if err != nil { t.Fatal(err) }
 if _, err := os.Stat(target); !errors.Is(err,os.ErrNotExist) { t.Fatalf("target left behind: %v",err) }
 if _, err := os.Stat(source); err != nil { t.Fatalf("source lost: %v",err) }
}
