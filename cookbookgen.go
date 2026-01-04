package main

import (
	"embed"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/alecthomas/kingpin/v2"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
	"gopkg.in/yaml.v3"
)

//go:embed template/recipe.html.tmpl
var recipeTemplate string

//go:embed template/index.html.tmpl
var indexTemplate string

//go:embed template/vendor/*
var vendor embed.FS

var (
	app = kingpin.New("cookbookgen", "A tool for generating a static HTML Recipe cookbook from YAML files.")

	overwrite = app.Flag("overwrite", "Overwrite existing files in the output directory.").Envar("OVERWRITE").Default("false").Bool()
	recipeDir = app.Flag("recipes", "Directory containing Recipe YAML files.").Envar("RECIPES").Default("./recipes").String()
	outputDir = app.Flag("output", "Output directory for generated HTML files.").Envar("OUTPUT").Default("./output").String()
)

type kind int

const (
	KindGroup kind = iota
	KindFlat
)
const TemplateDir = "template"
const VendorDir = "vendor"
const IndexHTML = "index.html"

type GroupOrFlat[T any] struct {
	Kind  kind
	Group *OrderedMap[[]T]
	Flat  *[]T
}

func (i *GroupOrFlat[T]) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind == yaml.MappingNode {
		var g OrderedMap[[]T]
		if err := value.Decode(&g); err != nil {
			return err
		}
		i.Group = &g
		i.Kind = KindGroup
		return nil
	}
	if value.Kind == yaml.SequenceNode {
		var f []T
		if err := value.Decode(&f); err != nil {
			return err
		}
		i.Flat = &f
		i.Kind = KindFlat
		return nil
	}
	return nil
}

type Entry[V any] struct {
	Key   string
	Value V
}

// OrderedMap is a helper type that can be used in structs for ordered parsing
type OrderedMap[V any] []Entry[V]

// UnmarshalYAML implements custom unmarshaling to preserve order
func (o *OrderedMap[V]) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("expected mapping node, got kind=%d", node.Kind)
	}

	var items []Entry[V]
	for i := 0; i < len(node.Content); i += 2 {
		keyNode := node.Content[i]
		valueNode := node.Content[i+1]

		var value V
		if err := valueNode.Decode(&value); err != nil {
			return err
		}

		items = append(items, Entry[V]{
			Key:   keyNode.Value,
			Value: value,
		})
	}

	*o = items
	return nil
}

type Ingredient struct {
	Name     string  `yaml:"name"`
	Quantity float64 `yaml:"quantity"`
	Unit     string  `yaml:"unit"`
}

type Recipe struct {
	Title        string                  `yaml:"title"`
	Description  string                  `yaml:"description"`
	Tags         []string                `yaml:"tags"`
	Servings     int                     `yaml:"servings"`
	Ingredients  GroupOrFlat[Ingredient] `yaml:"ingredients"`
	Instructions GroupOrFlat[string]     `yaml:"instructions"`
}

type RecipeItem struct {
	Name string
	Tags []string
	Link string
}

type RecipeList struct {
	Tags  []string
	Items []RecipeItem
}

type Generator struct {
	tmplIndex  *template.Template
	tmplRecipe *template.Template
	caser      cases.Caser

	tags    map[string]struct{}
	recipes []RecipeItem
}

func main() {
	// Parse command-line arguments
	_, err := app.Parse(os.Args[1:])
	checkErr(err, "Parsing command-line arguments failed")

	fmt.Printf("Generating cookbook to %s..\n", *outputDir)

	// Parse recipes
	recipes, err := parseRecipes(*recipeDir)
	checkErr(err, "Parsing recipes failed")

	// Generate HTML files
	g, err := NewGenerator()
	checkErr(err, "Failed initializing generator")
	checkErr(g.generate(recipes, *outputDir), "Generating HTML files failed")

	fmt.Println("Done!")
}

func NewGenerator() (*Generator, error) {
	// used to transform field names to title case
	caser := cases.Title(language.English)

	var templateFunctions = template.FuncMap{
		"join":  strings.Join,
		"title": caser.String,
	}

	tmplIndex, err := template.New("index").Funcs(templateFunctions).Parse(indexTemplate)
	if err != nil {
		return nil, err
	}

	tmplRecipe, err := template.New("Recipe").Funcs(templateFunctions).Parse(recipeTemplate)
	if err != nil {
		return nil, err
	}

	return &Generator{
		tmplIndex:  tmplIndex,
		tmplRecipe: tmplRecipe,
		caser:      caser,
		tags:       make(map[string]struct{}),
		recipes:    make([]RecipeItem, 0),
	}, nil
}

func (g *Generator) generate(recipes []Recipe, outputDir string) error {
	outputDir = filepath.Clean(outputDir)

	// Ensure output directory exists
	if err := os.MkdirAll(outputDir, os.ModePerm); err != nil {
		return fmt.Errorf("creating output directory: %w", err)
	}

	// Generate individual Recipe pages
	for _, r := range recipes {
		if err := g.recipe(r, outputDir); err != nil {
			return fmt.Errorf("generating recipe: %w", err)
		}
	}

	// Generate index page
	if err := g.index(outputDir); err != nil {
		return fmt.Errorf("generating overview: %w", err)
	}

	// Copy vendor assets to output directory
	root := filepath.Join(TemplateDir, VendorDir)
	dst := filepath.Join(outputDir, VendorDir)
	return copyEmbedFS(vendor, root, dst)
}

func (g *Generator) recipe(recipe Recipe, base string) error {
	title := strings.ReplaceAll(strings.ToLower(recipe.Title), " ", "-")
	fileName := filepath.Clean(filepath.Join(base, title+".html"))
	if fileExists(fileName) {
		if !*overwrite {
			return fmt.Errorf("%s already exists", fileName)
		}
		fmt.Printf("Overwriting recipe file %s\n", fileName)
	}

	o, err := os.Create(fileName)
	if err != nil {
		return err
	}
	defer closer(o)

	err = g.tmplRecipe.Execute(o, recipe)
	if err != nil {
		return err
	}

	// include link in Recipe list
	g.recipes = append(g.recipes, RecipeItem{
		Name: g.caser.String(recipe.Title),
		Tags: recipe.Tags,
		Link: filepath.Base(fileName),
	})

	for _, tag := range recipe.Tags {
		g.tags[tag] = struct{}{}
	}

	return nil
}

func (g *Generator) index(outputDir string) error {
	o, err := os.Create(filepath.Clean(filepath.Join(outputDir, IndexHTML)))
	if err != nil {
		return err
	}
	defer closer(o)

	// construct Recipe list for template
	list := RecipeList{
		Tags:  slices.Collect(maps.Keys(g.tags)),
		Items: g.recipes,
	}

	return g.tmplIndex.Execute(o, list)
}

func parseRecipes(directory string) ([]Recipe, error) {
	var recipes []Recipe

	directory = filepath.Clean(directory)
	entries, err := os.ReadDir(directory)
	if err != nil {
		return nil, err
	}

	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			fmt.Printf("Error reading %s: %s\n", entry.Name(), err)
			continue
		}
		if !isRecipeFile(info) {
			continue
		}

		path := filepath.Join(directory, entry.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			fmt.Printf("Error reading %s: %s\n", entry.Name(), err)
			continue
		}

		var recipe Recipe
		if err := yaml.Unmarshal(data, &recipe); err != nil {
			fmt.Printf("Error parsing %s: %s\n", entry.Name(), err)
			continue
		}

		recipes = append(recipes, recipe)
	}

	return recipes, nil
}

/***********************************************************************************************************************
* Helper Functions
************************************************************************************************************************/

// copyEmbedFS copies all files and directories from srcFS (rooted at srcDir) to dstDir.
func copyEmbedFS(src embed.FS, root, dst string) error {
	// Walk through the embedded files
	return fs.WalkDir(src, root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		// skip directories
		if d.IsDir() {
			return nil
		}

		// convert to relative path
		relPath, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		dstPath := filepath.Join(dst, relPath)

		// ensure parent directory exists
		if err := os.MkdirAll(filepath.Dir(dstPath), os.ModePerm); err != nil {
			return err
		}

		// open source file
		in, err := src.Open(path)
		if err != nil {
			return err
		}
		defer closer(in)

		// create destination
		out, err := os.Create(dstPath)
		if err != nil {
			return err
		}
		defer closer(out)

		// copy content
		if _, err := io.Copy(out, in); err != nil {
			return err
		}

		return nil
	})
}

// closer closes the given file and logs a fatal error if it fails.
func closer(o io.Closer) {
	if err := o.Close(); err != nil {
		fmt.Printf("Error closing: %s\n", err)
	}
}

// isRecipeFile checks whether the given file info corresponds to a Recipe YAML file
func isRecipeFile(info os.FileInfo) bool {
	return !info.IsDir() ||
		strings.HasSuffix(info.Name(), ".yaml") ||
		strings.HasSuffix(info.Name(), ".yml")
}

// fileExists checks whether a file exists at the given path
func fileExists(path string) bool {
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return false
	}
	if info == nil {
		return false
	}
	return !info.IsDir()
}

// checkErr checks for an error and exits the program with a message if it exists.
func checkErr(err error, msg string) {
	if err != nil {
		fmt.Printf("%s: %s\n", msg, err.Error())
		os.Exit(1)
	}
}
