package main

import (
	"log"
	"os"
	"strings"
	"toolkit/cmd"
	"toolkit/pkg/inst"
	passes "toolkit/pkg/inst/passes"
)

func main() {
	cmd.ParseFlags()
	if err := cmd.ValidateGranularity(cmd.Opts.Granularity); err != nil {
		log.Fatal(err)
	}
	if cmd.Opts.Dir != "" {
		files := cmd.ListFiles(cmd.Opts.Dir, func(s string) bool {
			return strings.Contains(s, ".go")
		})

		failed := 0
		for _, file := range files {
			reg := newRegistry()

			err := cmd.HandleSrcFile(file, reg, reg.ListOfPassNames())
			log.Println("Inst " + file)
			if err != nil {
				log.Printf("error %v", err.Error())
				failed++
			}
		}
		// 有失败文件时以非零退出码结束，避免调度方误判全部成功
		if failed > 0 {
			os.Exit(1)
		}
	} else {
		if cmd.Opts.File == "" {
			log.Fatalf("Need source file")
		}
		reg := newRegistry()

		if err := cmd.HandleSrcFile(cmd.Opts.File, reg, reg.ListOfPassNames()); err != nil {
			log.Printf("error %v", err.Error())
			os.Exit(1)
		}
	}
}

func newRegistry() *inst.PassRegistry {
	reg := inst.NewPassRegistry()

	reg.Register("gort", func() inst.InstPass {
		return &passes.GoroutinePass{DisableAfterGo: cmd.Opts.NoAfterGo, EmitSites: cmd.Opts.EmitSites}
	})
	reg.Register("channel", func() inst.InstPass { return &passes.ChRecPass{} })
	reg.Register("select", func() inst.InstPass { return &passes.SelectPass{} })
	reg.Register("waitgroup", func() inst.InstPass { return &passes.WgPass{} })
	reg.Register("test", func() inst.InstPass { return &passes.TestPass{Pos: cmd.Opts.Pos} })
	return reg
}
