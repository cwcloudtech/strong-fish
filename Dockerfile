# syntax=docker/dockerfile:1

ARG NODE_IMAGE_TAG=20-alpine
ARG GOLANG_IMAGE_TAG=1.26-alpine
ARG ALPINE_IMAGE_TAG=3.20
ARG NGINX_IMAGE_TAG=1.27-alpine
ARG FLUTTER_IMAGE_TAG=3.44.0

# Stage ui build
FROM node:${NODE_IMAGE_TAG} AS ui-build
WORKDIR /app
RUN npm i -g pnpm
# .npmrc pins node-linker=hoisted: react-scripts' eslint setup resolves
# eslint-config-react-app twice under pnpm's symlinked store ("Plugin react was
# conflicted") and needs a flat node_modules, as npm gave it.
COPY sf-ui/package.json sf-ui/pnpm-lock.yaml sf-ui/.npmrc sf-ui/pnpm-workspace.yaml ./
RUN pnpm install --frozen-lockfile
COPY sf-ui/ ./
COPY manifest.json ./manifest.json
RUN pnpm run build:docker

# Stage wiki build: the Docusaurus documentation site (sf-wiki), served on its
# own domain rather than from the app - it is public, static, and changes on a
# different rhythm than the product.
FROM node:${NODE_IMAGE_TAG} AS wiki-build
WORKDIR /app
RUN npm i -g pnpm
COPY sf-wiki/package.json sf-wiki/pnpm-lock.yaml sf-wiki/pnpm-workspace.yaml ./
RUN pnpm install --frozen-lockfile
COPY sf-wiki/ ./
RUN pnpm run build

# Stage api build
FROM golang:${GOLANG_IMAGE_TAG} AS api-build
WORKDIR /app
COPY sf-api/go.mod sf-api/go.sum ./
RUN go mod download
COPY sf-api/ ./
COPY manifest.json ./manifest.json
RUN CGO_ENABLED=0 go build -o /out/sf-api .

# Stage mobile build (android only)
FROM ghcr.io/cirruslabs/flutter:${FLUTTER_IMAGE_TAG} AS mobile-build
WORKDIR /app

# Where the installed app looks for a newer build, and where it downloads it
# from. Two different hosts on purpose: /v1/mobile-app is served by the API,
# while the APK itself is published alongside the frontend. Baked in at build
# time rather than read from the session, so a scanned QR code cannot redirect
# which package this device installs.
ARG SF_UPDATE_URL=https://api.strong-fish.com
ARG SF_DOWNLOAD_URL=https://www.strong-fish.com
# The CWCloud console root the AI screens link to (<it>/signup) when the API
# does not serve one; the API's SF_CWCLOUD_CONSOLE_URL wins at runtime.
ARG SF_CWCLOUD_CONSOLE_URL=https://console.cwcloud.tech

COPY sf-mobile/ ./
COPY VERSION ./VERSION

# The APK is signed with a persistent key supplied as a build secret, never
# baked into an image layer. Without it (local builds) the mounted file is empty
# and Gradle falls back to debug signing - fine for a test install, but a
# release must keep the same key or self-updates break with "App not installed".
RUN --mount=type=secret,id=mobile_keystore,target=/run/secrets/mobile_keystore.jks \
    --mount=type=secret,id=mobile_keystore_password,env=MOBILE_KEYSTORE_PASSWORD \
    --mount=type=secret,id=mobile_key_alias,env=MOBILE_KEY_ALIAS \
    --mount=type=secret,id=mobile_key_password,env=MOBILE_KEY_PASSWORD \
    VERSION="$(cat VERSION)" && \
    ANDROID_VERSION_CODE="$(echo "${VERSION}" | awk -F. '{printf "%d%02d%02d", $1, $2, $3}')" && \
    sed -i "s/^version: .*/version: ${VERSION}+${ANDROID_VERSION_CODE}/" pubspec.yaml && \
    flutter pub get && \
    if [ -s /run/secrets/mobile_keystore.jks ]; then export MOBILE_KEYSTORE_PATH=/run/secrets/mobile_keystore.jks; fi && \
    flutter build apk --release \
      --dart-define=SF_UPDATE_URL="${SF_UPDATE_URL}" \
      --dart-define=SF_DOWNLOAD_URL="${SF_DOWNLOAD_URL}" \
      --dart-define=SF_CWCLOUD_CONSOLE_URL="${SF_CWCLOUD_CONSOLE_URL}" && \
    mv /app/build/app/outputs/flutter-apk/app-release.apk "/app/build/app/outputs/flutter-apk/strong-fish-v${VERSION}.apk"

# Stage api run
FROM alpine:${ALPINE_IMAGE_TAG} AS api
RUN apk add --no-cache ca-certificates
COPY --from=api-build /out/sf-api /usr/local/bin/sf-api
COPY --from=api-build /app/manifest.json /manifest.json
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/sf-api"]

# Stage ui run
FROM nginx:${NGINX_IMAGE_TAG} AS ui
COPY --from=ui-build /app/build /usr/share/nginx/html
COPY --from=ui-build /app/manifest.json /usr/share/nginx/html/manifest-version.json
COPY .docker/nginx/default.conf /etc/nginx/conf.d/default.conf
COPY .docker/nginx/docker-entrypoint.sh /docker-entrypoint.sh
ENTRYPOINT ["/docker-entrypoint.sh"]
CMD ["nginx", "-g", "daemon off;"]

# Stage wiki run.
# Stage wiki run. The same nginx config and entrypoint the app uses - the wiki
# is a static site behind the same reverse proxy, and the entrypoint's env
# substitution is what lets one image be pointed at any deployment.
FROM nginx:${NGINX_IMAGE_TAG} AS wiki
COPY .docker/nginx/default.conf /etc/nginx/conf.d/default.conf
COPY .docker/nginx/docker-entrypoint.sh /docker-entrypoint.sh
COPY --from=wiki-build /app/build /usr/share/nginx/html
COPY manifest.json /usr/share/nginx/html/manifest.json
RUN chmod +x /docker-entrypoint.sh && \
    chmod -R 755 /usr/share/nginx/html && \
    chown -R nginx:nginx /usr/share/nginx/html
ENTRYPOINT ["/docker-entrypoint.sh"]
CMD ["nginx", "-g", "daemon off;"]

# Stage ui-and-mobile run: serves the web app plus the downloadable builds.
FROM ui AS ui-and-mobile
COPY --from=mobile-build /app/build/app/outputs/flutter-apk/*.apk /usr/share/nginx/html/

# The iOS build, when there is one. It is not built here: Xcode and codesign
# are macOS-only, so ci/app/deliver-ios.sh produces the .ipa by hand on a Mac
# and commits it, and this stage only has to serve it.
#
# The whole directory is copied rather than the file, because COPY fails on a
# glob that matches nothing - and "the .ipa if there is one" has to keep
# working in the far more common case where nobody built one for this commit.
# The committed .gitkeep is what keeps the directory there for the copy to
# find.
#
# It lands in a staging directory and only the .ipa is moved out of it, so the
# web root holds the two downloads and nothing else: the .gitkeep is not worth
# serving, and a directory committed from a Mac collects .DS_Store sooner or
# later. The .apk above arrives through its own glob and is already clean.
COPY sf-mobile/dist/ /tmp/ios-build/
RUN mv /tmp/ios-build/*.ipa /usr/share/nginx/html/ 2>/dev/null || true; \
    rm -rf /tmp/ios-build; \
    chmod -R a+r /usr/share/nginx/html
