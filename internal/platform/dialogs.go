package platform

import "github.com/egoist/mygo"

func PickSkillArchive() (string, error) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Title: "选择技能压缩包", Filters: []mygo.FileFilter{{Name: "技能压缩包", Extensions: []string{"zip"}}}})
	if err != nil {
		return "", err
	}
	if len(paths) == 0 {
		return "", nil
	}
	return paths[0], nil
}

func PickSkillDirectory() (string, error) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Title: "选择技能文件夹", Directory: true})
	if err != nil {
		return "", err
	}
	if len(paths) == 0 {
		return "", nil
	}
	return paths[0], nil
}

// PickFiles opens the native multi-file attachment chooser.
func PickFiles() ([]string, error) {
	return mygo.Dialog.Open(mygo.OpenDialogOptions{Title: "添加附件", Multiple: true})
}
