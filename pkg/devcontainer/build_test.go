package devcontainer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gotest.tools/assert"

	"github.com/skevetter/devpod/pkg/devcontainer/config"
	"github.com/skevetter/devpod/pkg/devcontainer/feature"
	"github.com/skevetter/devpod/pkg/provider"
)

func TestFallbackContainerContextAndDockerfile(t *testing.T) {
	testCases := []struct {
		name string

		localFolder  string
		remoteFolder string
		context      string
		dockerfile   string

		expectedContext    string
		expectedDockerfile string
	}{
		{
			name: "simple",

			localFolder:  "/my/local/folder",
			remoteFolder: "/workspaces/test",
			context:      "/my/local/folder/context",
			dockerfile:   "/my/local/folder/Dockerfile",

			expectedContext:    "/workspaces/test/context",
			expectedDockerfile: "/workspaces/test/Dockerfile",
		},
		{
			name: "windows",

			localFolder:  "C:/my/local/folder",
			remoteFolder: "/workspaces/test",
			context:      "C:/my/local/folder",
			dockerfile:   "C:/my/local/folder/Dockerfile",

			expectedContext:    "/workspaces/test",
			expectedDockerfile: "/workspaces/test/Dockerfile",
		},
	}

	for _, testCase := range testCases {
		outContext, outDockerfile := getContainerContextAndDockerfile(testCase.localFolder, testCase.remoteFolder, testCase.context, testCase.dockerfile)
		assert.Equal(t, outContext, testCase.expectedContext, testCase.name)
		assert.Equal(t, outDockerfile, testCase.expectedDockerfile, testCase.name)
	}
}

func TestDockerlessFallbackImageWithFeatures(t *testing.T) {
	// Create a temp directory for the context
	tempDir, err := os.MkdirTemp("", "devpod-test-dockerless-")
	assert.NilError(t, err)
	defer os.RemoveAll(tempDir)

	// Create .devcontainer folder
	devcontainerDir := filepath.Join(tempDir, ".devcontainer")
	err = os.MkdirAll(devcontainerDir, 0755)
	assert.NilError(t, err)

	// Create features folder
	featuresDir := filepath.Join(devcontainerDir, "features")
	err = os.MkdirAll(featuresDir, 0755)
	assert.NilError(t, err)

	imageBase := "mcr.microsoft.com/devcontainers/base:ubuntu"

	// Simulate image-based config with features - set Origin so GetContextPath works
	parsedConfig := &config.SubstitutedConfig{
		Config: &config.DevContainerConfig{
			Origin: filepath.Join(tempDir, ".devcontainer", "devcontainer.json"),
			ImageContainer: config.ImageContainer{
				Image: imageBase,
			},
		},
	}

	buildInfo := &config.ImageBuildInfo{
		User: "root",
	}

	extendedBuildInfo := &feature.ExtendedBuildInfo{
		FeaturesBuildInfo: &feature.BuildInfo{
			FeaturesFolder:          featuresDir,
			DockerfileContent:       "RUN echo 'features installed'",
			DockerfilePrefixContent: "# Features prefix\n",
			BuildArgs:               map[string]string{},
		},
	}

	// Call dockerlessFallback with empty dockerfileContent (image-based config)
	// This simulates using "image" in devcontainer.json with features
	// Pass tempDir as both local and container workspace folder to avoid path transformation in test
	buildInfoResult, err := dockerlessFallback(
		tempDir,
		tempDir, // Use same path for container workspace to avoid path transformation
		parsedConfig,
		buildInfo,
		extendedBuildInfo,
		"", // empty dockerfileContent - this is the key for image-based config
		provider.BuildOptions{},
	)
	assert.NilError(t, err)
	assert.Assert(t, buildInfoResult.Dockerless != nil)

	// Read the generated Dockerfile
	dockerfileContent, err := os.ReadFile(buildInfoResult.Dockerless.Dockerfile)
	assert.NilError(t, err)

	// Verify the FROM instruction is present
	dockerfileStr := string(dockerfileContent)
	assert.Assert(t, len(dockerfileStr) > 0, "Dockerfile should not be empty")

	// The generated Dockerfile should contain FROM instruction with the image base
	assert.Assert(t, len(dockerfileStr) > 0, "Dockerfile should have content")

	// Check that it contains FROM instruction using the image
	// Note: The exact format may vary based on how RewriteDockerfile combines content
	// but it should start with FROM instruction since that's what we added
	assert.Assert(t, strings.Contains(dockerfileStr, "FROM "+imageBase),
		"Dockerfile should contain FROM instruction with image base, got: %s", dockerfileStr)
}
