"""Print the test-only tree for the two immutable public features. Does not change a ref or checkout."""
import os, re, subprocess, sys, tempfile
base="da1119c24500c546a802a6585b79031084dc1013"
head="75eb365648e4500e378ac3c116d902e0c53e5adb"
raw="c529e1a899ff371936006006da572c1ecbf96f5c"
def build(repo):
    env=dict(os.environ)
    def git(*args,data=None,ok=(0,)):
        r=subprocess.run(["git","-c","core.autocrlf=false","-c","merge.conflictStyle=merge",*args],cwd=repo,env=env,input=data,stdout=subprocess.PIPE,stderr=subprocess.PIPE)
        if r.returncode not in ok:raise ValueError("git command failed: "+args[0])
        return r.stdout
    assert git("merge-tree","--write-tree",base,head,ok=(1,)).splitlines()[0].decode()==raw
    with tempfile.TemporaryDirectory(prefix="bean-joint-index-") as d:
        env["GIT_INDEX_FILE"]=os.path.join(d,"index");git("read-tree",raw)
        for path in ["cmd/bean/main.go","docs/ba-06.md"]:
            s=git("show",raw+":"+path).decode("utf-8")
            pattern=r"^<<<<<<< "+base+r"\n([\s\S]*?)^=======\n([\s\S]*?)^>>>>>>> "+head+r"\n"
            matches=list(re.finditer(pattern,s,re.M));assert len(matches)==1
            m=matches[0];left,right=m.groups()
            if path.endswith(".go"):
                needle=" | comment TEXT"; addition=" | resume-code RUN NEXT_ATTEMPT"
                assert left.count(needle)==1 and addition not in left and right.count(addition)==1
                assert left.replace(" | list-late RUN OLD_ATTEMPT [AFTER_SHA256]","")==right.replace(addition,"")
                combined=left.replace(needle,addition+needle)
            else: combined=left.rstrip()+"\n\n"+right
            result=(s[:m.start()]+combined+s[m.end():]).encode("utf-8")
            blob=git("hash-object","-w","--stdin",data=result).strip().decode()
            git("update-index","--cacheinfo","100644",blob,path)
        return git("write-tree").strip().decode()
if __name__=="__main__":print(build(sys.argv[1] if len(sys.argv)>1 else "."))
