package importer

import (
	"context"
	"errors"
	"fmt"
	"github.com/openai/openai-go" // imported as openai
	"github.com/openai/openai-go/option"
	importModel "github.com/swimresults/import-service/model"
	"github.com/swimresults/service-core/misc"
	model "github.com/swimresults/swimresults-api/go/athleteapi"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// certificateRoot is the files volume, replaced in tests
var certificateRoot = "/app/assets/files/"

// certificateName asks the language model for the title of a certificate, replaced in tests
var certificateName = askCertificateName

// ImportCertificates splits the PDF files in the directory into pages and assigns each page to the athlete whose name is in
// it. A file that can't be processed is counted as failed, the others are still imported.
func ImportCertificates(directory string, meeting string, stg importModel.ImportCertificateSettings) (*importModel.ImportCertificateStats, error) {
	var stats importModel.ImportCertificateStats
	failed := func(path string, err error) {
		importError(fmt.Sprintf("certificate '%s' not imported", path), err)
		stats.Failed++
	}

	osDir := filepath.Join(certificateRoot, directory)
	fmt.Printf("reading certificates from: %s\n", osDir)

	entries, err := os.ReadDir(osDir)
	if err != nil {
		return &stats, err
	}

	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if err := splitCertificateFile(osDir, e.Name()); err != nil {
			failed(e.Name(), err)
		}
	}

	athletes, err := ac.GetAthletesByMeeting(meeting)
	if err != nil {
		return &stats, err
	}

	dirs, err := os.ReadDir(osDir)
	if err != nil {
		return &stats, err
	}

	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}

		files, err := os.ReadDir(filepath.Join(osDir, d.Name()))
		if err != nil {
			failed(d.Name(), err)
			continue
		}

		for _, f := range files {
			imported, err := importCertificatePage(directory, filepath.Join(d.Name(), f.Name()), meeting, athletes, stg)
			if err != nil {
				failed(filepath.Join(d.Name(), f.Name()), err)
			} else if imported {
				stats.Amount++
			}
		}
	}

	return &stats, nil
}

// splitCertificateFile writes every page of a PDF file into a directory with the name of the file
func splitCertificateFile(dir string, name string) error {
	path := filepath.Join(dir, name)
	outDir := filepath.Join(dir, substr(name, "."))
	if err := os.MkdirAll(outDir, 0755); err != nil {
		return err
	}
	out, err := exec.Command("qpdf", "--split-pages", path, filepath.Join(outDir, name)).CombinedOutput()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 3 { // only warnings, the pages were written
		return nil
	}
	if err != nil {
		return fmt.Errorf("split pages: %w: %s", err, out)
	}
	return nil
}

// importCertificatePage imports one page, false if no athlete of the meeting is named in it
func importCertificatePage(directory string, page string, meeting string, athletes []model.Athlete, stg importModel.ImportCertificateSettings) (imported bool, err error) {
	defer func() {
		if p := recover(); p != nil { // the PDF reader panics on some damaged files
			imported, err = false, fmt.Errorf("%v", p)
		}
	}()

	text, err := ReadPdf(filepath.Join(certificateRoot, directory, page))
	if err != nil {
		return false, err
	}

	athlete, found := findCertificateAthlete(misc.Aliasify(text), athletes)
	if !found {
		fmt.Printf("no athlete found for certificate '%s'\n", page)
		return false, nil
	}
	fmt.Printf("FOUND ATHLETE: %s - %s\n", athlete.Name, athlete.Team.Name)

	name, err := certificateName(stg.AiSystemPrompt, text)
	if err != nil {
		return false, err
	}

	if _, _, err = ac.ImportCertificate(name, athlete.Identifier, meeting, filepath.Join(directory, page)); err != nil {
		return false, err
	}
	return true, nil
}

func findCertificateAthlete(text string, athletes []model.Athlete) (model.Athlete, bool) {
	for _, a := range athletes {
		if isZeroID(a.Identifier) {
			continue
		}
		for _, alias := range a.Alias {
			if strings.Contains(text, alias) {
				return a, true
			}
		}
	}
	return model.Athlete{}, false
}

func askCertificateName(systemPrompt string, text string) (string, error) {
	c, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	client := openai.NewClient(option.WithAPIKey(os.Getenv("SR_IMPORT_OPENAI_KEY")))
	answer, err := client.Chat.Completions.New(c, openai.ChatCompletionNewParams{
		Messages: []openai.ChatCompletionMessageParamUnion{
			openai.SystemMessage(systemPrompt),
			openai.UserMessage(text),
		},
		Model: openai.ChatModelGPT4_1Mini,
	})
	if err != nil {
		return "", err
	}
	if len(answer.Choices) == 0 {
		return "", errors.New("no answer for the certificate name")
	}
	return answer.Choices[0].Message.Content, nil
}
