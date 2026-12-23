pipeline {
    agent none

    triggers {
        cron('0 3 * * *\n0 4 * * *')
    }

    environment {
        PROJECT_NAME = 'timezones'
        PROJECT_ORG = 'apimgr'
        INTERNAL_NAME = 'timezones'
        PROJECT_DESCRIPTION = 'Timezones provides a comprehensive reference dataset of world timezones through a versioned REST API, GraphQL endpoint, and web interface.'
        GIT_FQDN = 'github.com'
        REGISTRY = 'ghcr.io/apimgr/timezones'
        BINDIR = 'binaries'
    }

    stages {
        stage('Setup') {
            agent { label 'amd64' }
            steps {
                script {
                    if ((env.TAG_NAME ?: '') ==~ /^\d{14}-beta$/) {
                        env.BUILD_TYPE = 'beta'
                        env.VERSION = env.TAG_NAME
                    } else if (env.TAG_NAME) {
                        env.BUILD_TYPE = 'release'
                        env.VERSION = env.TAG_NAME.replaceFirst('^v', '')
                    } else if (env.BRANCH_NAME == 'main') {
                        env.BUILD_TYPE = 'devel'
                        env.VERSION = sh(script: 'git rev-parse --short=7 HEAD', returnStdout: true).trim()
                    } else {
                        env.BUILD_TYPE = 'dev'
                        env.VERSION = sh(script: 'date -u +"%Y%m%d%H%M%S"', returnStdout: true).trim() + '-dev'
                    }
                    env.COMMIT_ID = sh(script: 'git rev-parse --short=7 HEAD', returnStdout: true).trim()
                    env.BUILD_EPOCH = sh(script: 'date -u +%s', returnStdout: true).trim()
                    env.BUILD_DATE = sh(script: "date -u -d @${env.BUILD_EPOCH} +\"%Y-%m-%dT%H:%M:%SZ\"", returnStdout: true).trim()
                    env.OFFICIAL_SITE = sh(script: '[ -f site.txt ] && cat site.txt || echo "${OFFICIAL_SITE:-}"', returnStdout: true).trim()
                    env.LDFLAGS = "-s -w -X 'main.Version=${env.VERSION}' -X 'main.CommitID=${env.COMMIT_ID}' -X 'main.BuildEpoch=${env.BUILD_EPOCH}' -X 'main.OfficialSite=${env.OFFICIAL_SITE}'"
                    env.PROJECT_TMP_DIR = sh(script: 'printf "%s" "${TMPDIR:-$HOME/.local/tmp}/apimgr/timezones"', returnStdout: true).trim()
                    env.GO_CACHE = "${env.PROJECT_TMP_DIR}/go/mod"
                    env.GO_BUILD = "${env.PROJECT_TMP_DIR}/go/build"
                    env.BUILD_BIN_DIR = "${env.PROJECT_TMP_DIR}/go/bin"
                    env.RELDIR = "${env.PROJECT_TMP_DIR}/go/release"
                }
                sh 'mkdir -p "${BINDIR}" "${GO_CACHE}" "${GO_BUILD}" "${BUILD_BIN_DIR}" "${RELDIR}"'
            }
        }

        stage('Build') {
            parallel {
                stage('Linux AMD64') { agent { label 'amd64' } steps { script { buildAndStash('linux', 'amd64', '') } } }
                stage('Linux ARM64') { agent { label 'arm64' } steps { script { buildAndStash('linux', 'arm64', '') } } }
                stage('Darwin AMD64') { agent { label 'amd64' } steps { script { buildAndStash('darwin', 'amd64', '') } } }
                stage('Darwin ARM64') { agent { label 'amd64' } steps { script { buildAndStash('darwin', 'arm64', '') } } }
                stage('Windows AMD64') { agent { label 'amd64' } steps { script { buildAndStash('windows', 'amd64', '.exe') } } }
                stage('Windows ARM64') { agent { label 'amd64' } steps { script { buildAndStash('windows', 'arm64', '.exe') } } }
                stage('FreeBSD AMD64') { agent { label 'amd64' } steps { script { buildAndStash('freebsd', 'amd64', '') } } }
                stage('FreeBSD ARM64') { agent { label 'amd64' } steps { script { buildAndStash('freebsd', 'arm64', '') } } }
            }
        }

        stage('Lint') {
            agent { label 'amd64' }
            steps {
                sh '''
                    docker run --rm -i --name "${PROJECT_NAME}-lint-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" --no-healthcheck --memory=8g --cpus=2 --cpu-shares=256 -v "${WORKSPACE}:/app" \
                        -v "${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR}" \
                        -v "${GO_CACHE}:/usr/local/share/go/pkg/mod" \
                        -v "${GO_BUILD}:/usr/local/share/go/cache" \
                        -w /app -e GOMODCACHE=/usr/local/share/go/pkg/mod -e GOCACHE=/usr/local/share/go/cache casjaysdev/go:latest sh -s <<'CONTAINER'
                    set -e
                    go vet ./...
                    staticcheck ./...
                    if ls tests/*.sh >/dev/null 2>&1; then
                        shellcheck tests/*.sh
                        shfmt -d -i 2 -ci tests/*.sh
                    fi
                    CONTAINER
                '''
            }
        }

        stage('Test') {
            agent { label 'amd64' }
            steps {
                sh '''
                    mkdir -p "${PROJECT_TMP_DIR}/runs"
                    COVDIR=$(mktemp -d "${PROJECT_TMP_DIR}/runs/${INTERNAL_NAME}-XXXXXX")
                    trap 'rm -r -- "$COVDIR"' EXIT
                    docker run --rm -i --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" --no-healthcheck --memory=8g --cpus=2 --cpu-shares=256 -v "${WORKSPACE}:/app" \
                        -v "${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR}" \
                        -v "${GO_CACHE}:/usr/local/share/go/pkg/mod" \
                        -v "${GO_BUILD}:/usr/local/share/go/cache" \
                        -w /app -e PROJECT_TMP_DIR="${PROJECT_TMP_DIR}" -e COVDIR="${COVDIR}" \
                        -e GOMODCACHE=/usr/local/share/go/pkg/mod -e GOCACHE=/usr/local/share/go/cache casjaysdev/go:latest sh -s <<'CONTAINER'
                    set -e
                    mkdir -p "$COVDIR/data"
                    TMPDIR="$COVDIR" go test -cover ./... -args -test.gocoverdir="$COVDIR/data"
                    go tool covdata textfmt -i="$COVDIR/data" -o="$COVDIR/coverage.out"
                    PCT=$(go tool cover -func="$COVDIR/coverage.out" | awk '/^total:/ {gsub("%", "", $3); print int($3)}')
                    test "$PCT" -ge 60 || { echo "coverage ${PCT}% is below the 60% threshold"; exit 1; }
                    CONTAINER
                '''
            }
        }

        stage('Security') {
            parallel {
                stage('Secret scan') {
                    agent { label 'amd64' }
                    steps {
                        script {
                            def scheduled = !currentBuild.getBuildCauses('hudson.triggers.TimerTrigger$TimerTriggerCause').isEmpty()
                            def manual = !currentBuild.getBuildCauses('hudson.model.Cause$UserIdCause').isEmpty()
                            def base = ''
                            if (!scheduled && !manual && env.CHANGE_TARGET) {
                                sh 'git fetch --no-tags origin "$CHANGE_TARGET"'
                                base = sh(script: 'git merge-base "origin/$CHANGE_TARGET" "$GIT_COMMIT"', returnStdout: true).trim()
                            } else if (!scheduled && !manual) {
                                base = env.GIT_PREVIOUS_SUCCESSFUL_COMMIT ?: ''
                            }
                            def rangeArgs = base ? "--since-commit ${base} --branch ${env.GIT_COMMIT} --results=verified,unknown" : '--results=verified'
                            sh """
                                docker run --rm --name "${PROJECT_NAME}-\$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" --no-healthcheck --memory=4g --cpus=2 --cpu-shares=256 -v "${WORKSPACE}:/repo" -w /repo trufflesecurity/trufflehog@sha256:9c7a8325d43a4af2960d3f21d61a08981d8a1bf0542e007efa2e47097e386452 \\
                                    git file://. ${rangeArgs} --exclude-paths=.github/trufflehog-exclude.txt --fail
                            """
                        }
                    }
                }
                stage('Vulnerability scan') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" --no-healthcheck --memory=4g --cpus=2 --cpu-shares=256 -v "${WORKSPACE}:/app" \
                                -v "${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR}" \
                                -v "${GO_CACHE}:/usr/local/share/go/pkg/mod" \
                                -v "${GO_BUILD}:/usr/local/share/go/cache" \
                                -w /app -e GOMODCACHE=/usr/local/share/go/pkg/mod -e GOCACHE=/usr/local/share/go/cache casjaysdev/go:latest govulncheck ./...
                        '''
                    }
                }
                stage('Image scan') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            IMAGE=local/scan-target:ci
                            docker buildx create --name multiarch-builder --use 2>/dev/null || docker buildx use multiarch-builder
                            docker buildx build --load -t "$IMAGE" -f docker/Dockerfile \\
                                --build-arg VERSION="$VERSION" --build-arg COMMIT_ID="$COMMIT_ID" \\
                                --build-arg OFFICIAL_SITE="$OFFICIAL_SITE" --build-arg BUILD_DATE="$BUILD_DATE" \\
                                --build-arg BUILD_EPOCH="$BUILD_EPOCH" \\
                                --label "maintainer=$PROJECT_ORG" \\
                                --label "org.opencontainers.image.vendor=$PROJECT_ORG" \\
                                --label "org.opencontainers.image.authors=$PROJECT_ORG" \\
                                --label "org.opencontainers.image.title=$PROJECT_NAME" \\
                                --label "org.opencontainers.image.base.name=$PROJECT_NAME" \\
                                --label "org.opencontainers.image.description=$PROJECT_NAME - $PROJECT_DESCRIPTION" \\
                                --label "org.opencontainers.image.licenses=MIT" \\
                                --label "org.opencontainers.image.created=$BUILD_DATE" \\
                                --label "org.opencontainers.image.version=$VERSION" \\
                                --label "org.opencontainers.image.schema-version=$VERSION" \\
                                --label "org.opencontainers.image.revision=$COMMIT_ID" \\
                                --label "org.opencontainers.image.url=https://$GIT_FQDN/$PROJECT_ORG/$INTERNAL_NAME" \\
                                --label "org.opencontainers.image.source=https://$GIT_FQDN/$PROJECT_ORG/$INTERNAL_NAME" \\
                                --label "org.opencontainers.image.documentation=https://$GIT_FQDN/$PROJECT_ORG/$INTERNAL_NAME" \\
                                --label "org.opencontainers.image.vcs-type=Git" \\
                                --label "com.github.containers.toolbox=false" .
                            IMAGE="$IMAGE" bash tests/image.sh
                            docker save "$IMAGE" | docker run --rm -i --entrypoint sh \\
                                --name "${PROJECT_NAME}-trivy-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \\
                                aquasec/trivy@sha256:8f6bb947dbc528902e11f2f5be52f7b519f6a39d5d148f41166f2040499768fb \\
                                -c 'mkdir -p /tmp/apimgr/timezones && cat > /tmp/apimgr/timezones/image.tar && trivy image --input /tmp/apimgr/timezones/image.tar --exit-code 1 --severity CRITICAL,HIGH'
                        '''
                    }
                }
                stage('Workflow policy') {
                    agent { label 'amd64' }
                    steps {
                        sh 'bash tests/workflow-policy.sh'
                    }
                }
            }
        }

        stage('Release: Stable') {
            when { tag 'v*' }
            agent { label 'amd64' }
            steps {
                script { publishReleaseArtifacts() }
            }
        }

        stage('Release: Beta') {
            when { tag '*-beta' }
            agent { label 'amd64' }
            steps {
                script { publishReleaseArtifacts() }
            }
        }

        stage('Docker') {
            when { anyOf { buildingTag(); branch 'main' } }
            agent { label 'amd64' }
            steps {
                script {
                    def tags = "-t ${REGISTRY}:${COMMIT_ID}"
                    if (env.BUILD_TYPE == 'release') {
                        tags += " -t ${REGISTRY}:${VERSION} -t ${REGISTRY}:latest -t ${REGISTRY}:${new Date().format('yyMM')}"
                    } else if (env.BUILD_TYPE == 'beta') {
                        tags += " -t ${REGISTRY}:beta"
                    }
                    withCredentials([string(credentialsId: 'github-token', variable: 'GIT_TOKEN')]) {
                        sh 'printf "%s" "$GIT_TOKEN" | docker login ghcr.io -u "$PROJECT_ORG" --password-stdin'
                    }
                    sh "docker buildx create --name multiarch-builder --use 2>/dev/null || docker buildx use multiarch-builder"
                    sh """
                        docker buildx build -f docker/Dockerfile --platform linux/amd64,linux/arm64 \\
                            --build-arg VERSION='${VERSION}' --build-arg COMMIT_ID='${COMMIT_ID}' \\
                            --build-arg OFFICIAL_SITE='${OFFICIAL_SITE}' --build-arg BUILD_DATE='${BUILD_DATE}' \\
                            --build-arg BUILD_EPOCH='${BUILD_EPOCH}' \\
                            --label 'maintainer=${PROJECT_ORG}' \\
                            --label 'org.opencontainers.image.vendor=${PROJECT_ORG}' \\
                            --label 'org.opencontainers.image.authors=${PROJECT_ORG}' \\
                            --label 'org.opencontainers.image.title=${PROJECT_NAME}' \\
                            --label 'org.opencontainers.image.base.name=${PROJECT_NAME}' \\
                            --label 'org.opencontainers.image.description=${PROJECT_NAME} - ${PROJECT_DESCRIPTION}' \\
                            --label 'org.opencontainers.image.licenses=MIT' \\
                            --label 'org.opencontainers.image.created=${BUILD_DATE}' \\
                            --label 'org.opencontainers.image.version=${VERSION}' \\
                            --label 'org.opencontainers.image.schema-version=${VERSION}' \\
                            --label 'org.opencontainers.image.revision=${COMMIT_ID}' \\
                            --label 'org.opencontainers.image.url=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}' \\
                            --label 'org.opencontainers.image.source=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}' \\
                            --label 'org.opencontainers.image.documentation=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}' \\
                            --label 'org.opencontainers.image.vcs-type=Git' \\
                            --label 'com.github.containers.toolbox=false' \\
                            --annotation 'manifest:maintainer=${PROJECT_ORG}' \\
                            --annotation 'manifest:org.opencontainers.image.vendor=${PROJECT_ORG}' \\
                            --annotation 'manifest:org.opencontainers.image.authors=${PROJECT_ORG}' \\
                            --annotation 'manifest:org.opencontainers.image.title=${PROJECT_NAME}' \\
                            --annotation 'manifest:org.opencontainers.image.base.name=${PROJECT_NAME}' \\
                            --annotation 'manifest:org.opencontainers.image.description=${PROJECT_NAME} - ${PROJECT_DESCRIPTION}' \\
                            --annotation 'manifest:org.opencontainers.image.licenses=MIT' \\
                            --annotation 'manifest:org.opencontainers.image.created=${BUILD_DATE}' \\
                            --annotation 'manifest:org.opencontainers.image.version=${VERSION}' \\
                            --annotation 'manifest:org.opencontainers.image.schema-version=${VERSION}' \\
                            --annotation 'manifest:org.opencontainers.image.revision=${COMMIT_ID}' \\
                            --annotation 'manifest:org.opencontainers.image.url=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}' \\
                            --annotation 'manifest:org.opencontainers.image.source=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}' \\
                            --annotation 'manifest:org.opencontainers.image.documentation=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}' \\
                            --annotation 'manifest:org.opencontainers.image.vcs-type=Git' \\
                            --annotation 'manifest:com.github.containers.toolbox=false' \\
                            ${tags} --push .
                        docker pull '${REGISTRY}:${COMMIT_ID}'
                        IMAGE='${REGISTRY}:${COMMIT_ID}' bash tests/image.sh
                    """
                }
            }
        }

        stage('Docker: Devel') {
            when { branch 'main' }
            agent { label 'amd64' }
            steps {
                withCredentials([string(credentialsId: 'github-token', variable: 'GIT_TOKEN')]) {
                    sh 'printf "%s" "$GIT_TOKEN" | docker login ghcr.io -u "$PROJECT_ORG" --password-stdin'
                }
                sh 'docker buildx create --name multiarch-builder --use 2>/dev/null || docker buildx use multiarch-builder'
                    sh """
                        docker buildx build -f docker/Dockerfile.dev --platform linux/amd64,linux/arm64 \\
                            --build-arg VERSION=devel --build-arg COMMIT_ID='${COMMIT_ID}' \\
                            --build-arg OFFICIAL_SITE='${OFFICIAL_SITE}' --build-arg BUILD_DATE='${BUILD_DATE}' \\
                            --build-arg BUILD_EPOCH='${BUILD_EPOCH}' \\
                            --label 'maintainer=${PROJECT_ORG}' \\
                            --label 'org.opencontainers.image.vendor=${PROJECT_ORG}' \\
                            --label 'org.opencontainers.image.authors=${PROJECT_ORG}' \\
                            --label 'org.opencontainers.image.title=${PROJECT_NAME}' \\
                            --label 'org.opencontainers.image.base.name=${PROJECT_NAME}' \\
                            --label 'org.opencontainers.image.description=${PROJECT_NAME} - ${PROJECT_DESCRIPTION}' \\
                            --label 'org.opencontainers.image.licenses=MIT' \\
                            --label 'org.opencontainers.image.created=${BUILD_DATE}' \\
                            --label 'org.opencontainers.image.version=devel' \\
                            --label 'org.opencontainers.image.schema-version=devel' \\
                            --label 'org.opencontainers.image.revision=${COMMIT_ID}' \\
                            --label 'org.opencontainers.image.url=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}' \\
                            --label 'org.opencontainers.image.source=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}' \\
                            --label 'org.opencontainers.image.documentation=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}' \\
                            --label 'org.opencontainers.image.vcs-type=Git' \\
                            --label 'com.github.containers.toolbox=false' \\
                            --annotation 'manifest:maintainer=${PROJECT_ORG}' \\
                            --annotation 'manifest:org.opencontainers.image.vendor=${PROJECT_ORG}' \\
                            --annotation 'manifest:org.opencontainers.image.authors=${PROJECT_ORG}' \\
                            --annotation 'manifest:org.opencontainers.image.title=${PROJECT_NAME}' \\
                            --annotation 'manifest:org.opencontainers.image.base.name=${PROJECT_NAME}' \\
                            --annotation 'manifest:org.opencontainers.image.description=${PROJECT_NAME} - ${PROJECT_DESCRIPTION}' \\
                            --annotation 'manifest:org.opencontainers.image.licenses=MIT' \\
                            --annotation 'manifest:org.opencontainers.image.created=${BUILD_DATE}' \\
                            --annotation 'manifest:org.opencontainers.image.version=devel' \\
                            --annotation 'manifest:org.opencontainers.image.schema-version=devel' \\
                            --annotation 'manifest:org.opencontainers.image.revision=${COMMIT_ID}' \\
                            --annotation 'manifest:org.opencontainers.image.url=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}' \\
                            --annotation 'manifest:org.opencontainers.image.source=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}' \\
                            --annotation 'manifest:org.opencontainers.image.documentation=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}' \\
                            --annotation 'manifest:org.opencontainers.image.vcs-type=Git' \\
                            --annotation 'manifest:com.github.containers.toolbox=false' \\
                            -t '${REGISTRY}:devel' --push .
                        docker pull '${REGISTRY}:devel'
                        IMAGE='${REGISTRY}:devel' bash tests/image.sh
                    """
            }
        }
    }

    post {
        always {
            node('amd64') {
                cleanWs()
            }
        }
    }
}

def buildGo(String goos, String goarch, String extension) {
    sh """
        mkdir -p "\${BUILD_BIN_DIR}" "\${GO_CACHE}" "\${GO_BUILD}"
        docker run --rm --name "\${PROJECT_NAME}-\$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" --no-healthcheck --memory=8g --cpus=2 --cpu-shares=256 \\
            -v \"\${WORKSPACE}:/app\" \\
            -v \"\${PROJECT_TMP_DIR}:\${PROJECT_TMP_DIR}\" \\
            -v \"\${GO_CACHE}:/usr/local/share/go/pkg/mod\" \\
            -v \"\${GO_BUILD}:/usr/local/share/go/cache\" \\
            -w /app -e PROJECT_TMP_DIR=\"\${PROJECT_TMP_DIR}\" -e GOMODCACHE=/usr/local/share/go/pkg/mod -e GOCACHE=/usr/local/share/go/cache \\
            -e CGO_ENABLED=0 -e GOOS=${goos} -e GOARCH=${goarch} \\
            casjaysdev/go:latest go build -buildvcs=false -trimpath -ldflags \"\${LDFLAGS}\" \\
                -o \"\${BUILD_BIN_DIR}/timezones-${goos}-${goarch}${extension}\" ./src
        docker run --rm --name "\${PROJECT_NAME}-\$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" --no-healthcheck --memory=8g --cpus=2 --cpu-shares=256 \\
            -v \"\${WORKSPACE}:/app\" -v \"\${PROJECT_TMP_DIR}:\${PROJECT_TMP_DIR}\" -v \"\${GO_CACHE}:/usr/local/share/go/pkg/mod\" \\
            -v \"\${GO_BUILD}:/usr/local/share/go/cache\" -w /app \\
            -e PROJECT_TMP_DIR=\"\${PROJECT_TMP_DIR}\" -e GOMODCACHE=/usr/local/share/go/pkg/mod -e GOCACHE=/usr/local/share/go/cache \\
            -e CGO_ENABLED=0 -e GOOS=${goos} -e GOARCH=${goarch} \\
            casjaysdev/go:latest go build -buildvcs=false -trimpath -ldflags \"\${LDFLAGS}\" \\
                -o \"\${BUILD_BIN_DIR}/timezones-cli-${goos}-${goarch}${extension}\" ./src/client
    """
    if (goos in ['linux', 'darwin', 'windows']) {
        sh """
            docker run --rm --no-healthcheck --name "\${PROJECT_NAME}-gui-\$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" --memory=8g --cpus=2 --cpu-shares=256 \\
                -v "\${WORKSPACE}:/app" -v "\${GO_CACHE}:/usr/local/share/go/pkg/mod" \\
                -v "\${PROJECT_TMP_DIR}:\${PROJECT_TMP_DIR}" \\
                -v "\${GO_BUILD}:/usr/local/share/go/cache" -w /app \\
                -e PROJECT_TMP_DIR="\${PROJECT_TMP_DIR}" -e GOMODCACHE=/usr/local/share/go/pkg/mod -e GOCACHE=/usr/local/share/go/cache \\
                -e CGO_ENABLED=0 -e GOOS=${goos} -e GOARCH=${goarch} \\
                casjaysdev/go:latest go build -buildvcs=false -trimpath -tags gui -ldflags "\${LDFLAGS}" \\
                    -o "\${BUILD_BIN_DIR}/timezones-cli-gui-${goos}-${goarch}${extension}" ./src/client
        """
    }
}

def buildAndStash(String goos, String goarch, String extension) {
    buildGo(goos, goarch, extension)
    sh """
        cp "\${BUILD_BIN_DIR}/timezones-${goos}-${goarch}${extension}" "\${BINDIR}/"
        cp "\${BUILD_BIN_DIR}/timezones-cli-${goos}-${goarch}${extension}" "\${BINDIR}/"
    """
    if (goos in ['linux', 'darwin', 'windows']) {
        sh "cp \"\${BUILD_BIN_DIR}/timezones-cli-gui-${goos}-${goarch}${extension}\" \"\${BINDIR}/\""
    }
    def artifacts = [
        "${BINDIR}/timezones-${goos}-${goarch}${extension}",
        "${BINDIR}/timezones-cli-${goos}-${goarch}${extension}"
    ]
    if (goos in ['linux', 'darwin', 'windows']) {
        artifacts << "${BINDIR}/timezones-cli-gui-${goos}-${goarch}${extension}"
    }
    stash name: "timezones-${goos}-${goarch}", includes: artifacts.join(',')
}

def unstashBuildMatrix() {
    ['linux-amd64', 'linux-arm64', 'darwin-amd64', 'darwin-arm64', 'windows-amd64', 'windows-arm64', 'freebsd-amd64', 'freebsd-arm64'].each { target ->
        unstash "timezones-${target}"
    }
}

def publishReleaseArtifacts() {
    unstashBuildMatrix()
    sh '''
        mkdir -p "${RELDIR}"
        cp "${BINDIR}"/timezones-* "${RELDIR}/"
        printf '%s\\n' "${VERSION}" > "${RELDIR}/version.txt"
        tar --exclude='.git' --exclude='.github' --exclude='.gitea' --exclude='.forgejo' \\
            --exclude='binaries' --exclude='releases' --exclude='*.tar.gz' \\
            -czf "${RELDIR}/timezones-${VERSION}-source.tar.gz" .
        docker run --rm --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" --no-healthcheck --memory=8g --cpus=2 --cpu-shares=256 -v "${WORKSPACE}:/app" -v "${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR}" -v "${GO_CACHE}:/usr/local/share/go/pkg/mod" -v "${GO_BUILD}:/usr/local/share/go/cache" -w /app -e PROJECT_TMP_DIR="${PROJECT_TMP_DIR}" -e GOMODCACHE=/usr/local/share/go/pkg/mod -e GOCACHE=/usr/local/share/go/cache casjaysdev/go:latest \\
            cyclonedx-gomod mod -json -output "${RELDIR}/timezones-${VERSION}-sbom.cdx.json"
        cd "${RELDIR}"
        sha256sum * > sha256.txt
        sha512sum * > sha512.txt
        cp "${RELDIR}"/* "${WORKSPACE}/${BINDIR}/"
    '''
    archiveArtifacts artifacts: 'binaries/*', fingerprint: true
}
